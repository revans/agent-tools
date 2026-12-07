// s3pull: bulk-download (and optionally zip) objects from an S3 prefix.
//
// S3 cannot zip objects itself (no compute), so zipping happens here, streamed
// while downloading. Downloads are parallel, resumable (size match = skip),
// and written atomically (.part then rename).
package main

import (
	"archive/zip"
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/credentials"
	"github.com/aws/aws-sdk-go-v2/feature/s3/manager"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/smithy-go/logging"
)

type creds struct {
	key, secret, token, region, bucket string
}

// parseCreds reads KEY=VALUE lines (env style, optional "export") or an AWS
// INI file. With -profile, only that [section] is read; otherwise all lines.
func parseCreds(file, profile string) (creds, error) {
	var c creds
	f, err := os.Open(file)
	if err != nil {
		return c, err
	}
	defer f.Close()
	section := ""
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") || strings.HasPrefix(line, ";") {
			continue
		}
		if strings.HasPrefix(line, "[") && strings.HasSuffix(line, "]") {
			section = strings.TrimSpace(strings.TrimSuffix(strings.TrimPrefix(strings.TrimPrefix(line, "["), "profile "), "]"))
			section = strings.TrimPrefix(section, "profile ")
			continue
		}
		if profile != "" && section != profile {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		k, v, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		k = strings.ToLower(strings.TrimSpace(k))
		v = strings.Trim(strings.TrimSpace(v), `"'`)
		switch k {
		case "aws_access_key_id", "access_key_id", "access_key":
			c.key = v
		case "aws_secret_access_key", "secret_access_key", "secret_key":
			c.secret = v
		case "aws_session_token", "session_token":
			c.token = v
		case "aws_region", "aws_default_region", "region":
			c.region = v
		case "bucket", "s3_bucket", "aws_bucket":
			c.bucket = v
		}
	}
	if err := sc.Err(); err != nil {
		return c, err
	}
	if c.key == "" || c.secret == "" {
		return c, fmt.Errorf("%s: no access key id / secret found (profile %q)", file, profile)
	}
	return c, nil
}

type obj struct {
	key  string
	size int64
}

func humanBytes(n int64) string {
	const u = 1024
	if n < u {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(u), 0
	for m := n / u; m >= u; m /= u {
		div *= u
		exp++
	}
	return fmt.Sprintf("%.2f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}

// localPath maps an S3 key to a safe path under dir.
func localPath(dir, key, strip string) (string, error) {
	rel := strings.TrimPrefix(key, strip)
	rel = strings.TrimLeft(rel, "/")
	clean := path.Clean(rel)
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || path.IsAbs(clean) {
		return "", fmt.Errorf("unsafe key %q", key)
	}
	return filepath.Join(dir, filepath.FromSlash(clean)), nil
}

func main() {
	var (
		credFile = flag.String("creds", "", "credentials file (KEY=VALUE or AWS INI); default: the [s3pull] account in the shared config")
		account  = flag.String("account", "", "account name in the shared config (default: its default, or the only one)")
		cfgPath  = flag.String("config", "", "config file (default: $S3PULL_CONFIG, then the shared agent-tools config)")
		initCfg  = flag.Bool("init", false, "add a starter [s3pull] table to ~/.config/agent-tools/config.toml and exit")
		profile  = flag.String("profile", "", "section name when creds file is INI with several profiles")
		bucket   = flag.String("bucket", "", "bucket (or set `bucket=` in the creds file)")
		prefix   = flag.String("prefix", "", "key prefix (a 'directory') to pull")
		out      = flag.String("out", "./s3-download", "output directory")
		workers  = flag.Int("workers", 32, "parallel files")
		parts    = flag.Int("part-concurrency", 4, "parallel ranges per large file")
		exts     = flag.String("ext", "", "only keys ending in these extensions, comma list (e.g. csv,json,gz)")
		strip    = flag.String("strip-prefix", "", "remove this leading text from keys when writing locally (default: keep full key)")
		zipPath  = flag.String("zip", "", "write everything into this .zip instead of loose files")
		dry      = flag.Bool("dry-run", false, "list count and total size, download nothing")
		region   = flag.String("region", "", "override region (auto-detected from the bucket otherwise)")
		find     = flag.String("find", "", "find directories with this name under -prefix (case-insensitive substring) and print their full paths")
		exact    = flag.Bool("exact", false, "with -find: name must match a whole directory name")
		depth    = flag.Int("depth", 8, "with -find: how many folder levels to search below -prefix")
		endpoint = flag.String("endpoint", "", "custom S3-compatible endpoint URL (path-style); requires -region")
	)
	flag.Parse()
	if *initCfg || (flag.NArg() == 1 && flag.Arg(0) == "init") {
		dest, err := initConfig()
		if err != nil {
			fatal(err)
		}
		fmt.Printf("wrote a starter [s3pull] table to %s\nset GIERD_AWS_ACCESS_KEY_ID and GIERD_AWS_SECRET_ACCESS_KEY, then try: s3pull -prefix PATH/ -bucket B -dry-run\n", dest)
		return
	}
	var c creds
	var err error
	if *credFile != "" {
		c, err = parseCreds(*credFile, *profile)
	} else {
		c, err = credsFromConfig(*cfgPath, *account)
	}
	if err != nil {
		fatal(err)
	}
	if *bucket == "" {
		*bucket = c.bucket
	}
	if *bucket == "" {
		fatal(errors.New("no bucket: pass -bucket or put bucket=... in the creds file"))
	}
	if *region != "" {
		c.region = *region
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	provider := credentials.NewStaticCredentialsProvider(c.key, c.secret, c.token)
	if c.region == "" {
		// bootstrap region lookup
		boot, err := config.LoadDefaultConfig(ctx, config.WithRegion("us-east-1"), config.WithCredentialsProvider(provider))
		if err != nil {
			fatal(err)
		}
		r, err := manager.GetBucketRegion(ctx, s3.NewFromConfig(boot), *bucket)
		if err != nil {
			fatal(fmt.Errorf("could not detect region for bucket %q (pass -region): %w", *bucket, err))
		}
		c.region = r
	}
	cfg, err := config.LoadDefaultConfig(ctx,
		config.WithRegion(c.region),
		config.WithCredentialsProvider(provider),
		config.WithRetryMaxAttempts(8),
		config.WithLogger(logging.Nop{}),
	)
	if err != nil {
		fatal(err)
	}
	client := s3.NewFromConfig(cfg, func(o *s3.Options) {
		if *endpoint != "" {
			o.BaseEndpoint = endpoint
			o.UsePathStyle = true
		}
	})

	var extList []string
	for _, e := range strings.Split(*exts, ",") {
		if e = strings.TrimSpace(e); e != "" {
			extList = append(extList, "."+strings.TrimPrefix(strings.ToLower(e), "."))
		}
	}
	match := func(k string) bool {
		if strings.HasSuffix(k, "/") {
			return false
		}
		if len(extList) == 0 {
			return true
		}
		lk := strings.ToLower(k)
		for _, e := range extList {
			if strings.HasSuffix(lk, e) {
				return true
			}
		}
		return false
	}

	if *find != "" {
		findDirs(ctx, client, *bucket, *prefix, *find, *exact, *depth, *workers)
		return
	}

	// --- list ---
	if *dry {
		var n, total int64
		pg := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: prefix})
		for pg.HasMorePages() {
			p, err := pg.NextPage(ctx)
			if err != nil {
				fatal(err)
			}
			for _, o := range p.Contents {
				if match(aws.ToString(o.Key)) {
					n++
					total += aws.ToInt64(o.Size)
				}
			}
		}
		fmt.Printf("s3://%s/%s (%s): %d files, %s\n", *bucket, *prefix, c.region, n, humanBytes(total))
		return
	}

	// --- zip target (single writer, guarded) ---
	var (
		zw   *zip.Writer
		zmu  sync.Mutex
		zf   *os.File
		tmpD string
	)
	if *zipPath != "" {
		if err := os.MkdirAll(filepath.Dir(*zipPath), 0o755); err != nil {
			fatal(err)
		}
		zf, err = os.Create(*zipPath + ".part")
		if err != nil {
			fatal(err)
		}
		zw = zip.NewWriter(zf)
		tmpD, err = os.MkdirTemp(filepath.Dir(*zipPath), ".s3pull-tmp-")
		if err != nil {
			fatal(err)
		}
		defer os.RemoveAll(tmpD)
	} else if err := os.MkdirAll(*out, 0o755); err != nil {
		fatal(err)
	}

	dl := manager.NewDownloader(client, func(d *manager.Downloader) {
		d.Concurrency = *parts
		d.PartSize = 16 << 20
	})

	var (
		doneN, skipN, failN int64
		doneB, tmpSeq       int64
		totalN, totalB      int64
		listed              int32
		failMu              sync.Mutex
		fails               []string
	)
	jobs := make(chan obj, *workers*4)

	// lister
	go func() {
		defer close(jobs)
		pg := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: bucket, Prefix: prefix})
		for pg.HasMorePages() {
			p, err := pg.NextPage(ctx)
			if err != nil {
				fmt.Fprintln(os.Stderr, "list error:", err)
				atomic.AddInt64(&failN, 1)
				cancel()
				return
			}
			for _, o := range p.Contents {
				k := aws.ToString(o.Key)
				if !match(k) {
					continue
				}
				atomic.AddInt64(&totalN, 1)
				atomic.AddInt64(&totalB, aws.ToInt64(o.Size))
				select {
				case jobs <- obj{k, aws.ToInt64(o.Size)}:
				case <-ctx.Done():
					return
				}
			}
		}
		atomic.StoreInt32(&listed, 1)
	}()

	fail := func(k string, e error) {
		atomic.AddInt64(&failN, 1)
		failMu.Lock()
		fails = append(fails, fmt.Sprintf("%s\t%v", k, e))
		failMu.Unlock()
	}

	var wg sync.WaitGroup
	for i := 0; i < *workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for o := range jobs {
				if ctx.Err() != nil {
					return
				}
				if zw != nil {
					dst := filepath.Join(tmpD, fmt.Sprintf("%d", atomic.AddInt64(&tmpSeq, 1)))
					if err := fetch(ctx, dl, *bucket, o.key, dst); err != nil {
						fail(o.key, err)
						continue
					}
					zmu.Lock()
					err := addToZip(zw, strings.TrimLeft(strings.TrimPrefix(o.key, *strip), "/"), dst)
					zmu.Unlock()
					os.Remove(dst)
					if err != nil {
						fail(o.key, err)
						continue
					}
				} else {
					dst, err := localPath(*out, o.key, *strip)
					if err != nil {
						fail(o.key, err)
						continue
					}
					if st, err := os.Stat(dst); err == nil && st.Size() == o.size {
						atomic.AddInt64(&skipN, 1)
						continue
					}
					if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
						fail(o.key, err)
						continue
					}
					part := dst + ".part"
					if err := fetch(ctx, dl, *bucket, o.key, part); err != nil {
						os.Remove(part)
						fail(o.key, err)
						continue
					}
					if err := os.Rename(part, dst); err != nil {
						fail(o.key, err)
						continue
					}
				}
				atomic.AddInt64(&doneN, 1)
				atomic.AddInt64(&doneB, o.size)
			}
		}()
	}

	// progress
	stop := make(chan struct{})
	start := time.Now()
	go func() {
		t := time.NewTicker(2 * time.Second)
		defer t.Stop()
		for {
			select {
			case <-stop:
				return
			case <-t.C:
				el := time.Since(start).Seconds()
				fmt.Fprintf(os.Stderr, "\r%d done, %d skipped, %d failed of %d%s | %s | %s/s   ",
					atomic.LoadInt64(&doneN), atomic.LoadInt64(&skipN), atomic.LoadInt64(&failN),
					atomic.LoadInt64(&totalN), map[bool]string{true: "", false: "+"}[atomic.LoadInt32(&listed) == 1],
					humanBytes(atomic.LoadInt64(&doneB)), humanBytes(int64(float64(atomic.LoadInt64(&doneB))/el)))
			}
		}
	}()

	wg.Wait()
	close(stop)

	if zw != nil {
		cerr := zw.Close()
		if e := zf.Close(); cerr == nil {
			cerr = e
		}
		if cerr == nil && atomic.LoadInt64(&failN) == 0 {
			cerr = os.Rename(*zipPath+".part", *zipPath)
		}
		if cerr != nil {
			fatal(cerr)
		}
	}

	fmt.Fprintf(os.Stderr, "\n%d downloaded (%s), %d skipped, %d failed in %s\n",
		doneN, humanBytes(doneB), skipN, failN, time.Since(start).Round(time.Second))
	if len(fails) > 0 {
		lf := "s3pull-failures.tsv"
		os.WriteFile(lf, []byte(strings.Join(fails, "\n")+"\n"), 0o644)
		fmt.Fprintf(os.Stderr, "failures listed in %s; rerun the same command to retry them\n", lf)
		if zw != nil {
			fmt.Fprintf(os.Stderr, "zip left as %s.part because of failures\n", *zipPath)
		}
		os.Exit(1)
	}
}

func fetch(ctx context.Context, dl *manager.Downloader, bucket, key, dst string) error {
	f, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, err = dl.Download(ctx, f, &s3.GetObjectInput{Bucket: &bucket, Key: &key})
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}

func addToZip(zw *zip.Writer, name, src string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	w, err := zw.Create(name) // Deflate
	if err != nil {
		return err
	}
	_, err = io.Copy(w, in)
	return err
}

func fatal(err error) {
	fmt.Fprintln(os.Stderr, "error:", err)
	os.Exit(1)
}

// findDirs searches folder names breadth-first using delimiter listings, so
// only "directories" are listed, never every object. Matches are not descended into.
func findDirs(ctx context.Context, client *s3.Client, bucket, prefix, name string, exact bool, maxDepth, workers int) {
	want := strings.ToLower(strings.Trim(name, "/"))
	isMatch := func(p string) bool {
		seg := strings.ToLower(path.Base(strings.TrimSuffix(p, "/")))
		if exact {
			return seg == want
		}
		return strings.Contains(seg, want)
	}
	level := []string{prefix}
	found := 0
	var mu sync.Mutex
	for d := 1; d <= maxDepth && len(level) > 0; d++ {
		var next []string
		sem := make(chan struct{}, workers)
		var wg sync.WaitGroup
		var firstErr error
		for _, pre := range level {
			wg.Add(1)
			sem <- struct{}{}
			go func(pre string) {
				defer wg.Done()
				defer func() { <-sem }()
				pg := s3.NewListObjectsV2Paginator(client, &s3.ListObjectsV2Input{Bucket: &bucket, Prefix: aws.String(pre), Delimiter: aws.String("/")})
				for pg.HasMorePages() {
					pgv, err := pg.NextPage(ctx)
					if err != nil {
						mu.Lock()
						if firstErr == nil {
							firstErr = err
						}
						mu.Unlock()
						return
					}
					for _, cp := range pgv.CommonPrefixes {
						p := aws.ToString(cp.Prefix)
						mu.Lock()
						if isMatch(p) {
							found++
							fmt.Printf("s3://%s/%s\n", bucket, p)
						} else {
							next = append(next, p)
						}
						mu.Unlock()
					}
				}
			}(pre)
		}
		wg.Wait()
		if firstErr != nil {
			fatal(firstErr)
		}
		fmt.Fprintf(os.Stderr, "level %d: %d folders searched, %d matches so far\n", d, len(level), found)
		level = next
	}
	if len(level) > 0 {
		fmt.Fprintf(os.Stderr, "stopped at -depth %d with %d folders unsearched (raise -depth)\n", maxDepth, len(level))
	}
	if found == 0 {
		fmt.Fprintln(os.Stderr, "no matching directory found")
		os.Exit(1)
	}
	fmt.Fprintln(os.Stderr, "pull one with: s3pull -creds FILE -bucket", bucket, "-prefix <path above, without s3://bucket/>")
}
