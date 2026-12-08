package main

import (
	"context"
	"errors"

	"github.com/digitalocean/godo"
)

// Container registry calls (/v2/registries). Everything here is a GET.

func (g *godoCloud) ListRegistries(ctx context.Context) ([]*godo.Registry, error) {
	regs, _, err := g.c.Registries.List(ctx)
	return regs, err
}

// ListRepositories follows the page tokens this endpoint uses instead of page numbers.
func (g *godoCloud) ListRepositories(ctx context.Context, registry string) ([]*godo.RepositoryV2, error) {
	var all []*godo.RepositoryV2
	opt := &godo.TokenListOptions{PerPage: 200}
	for i := 0; i < 1000; i++ {
		items, resp, err := g.c.Registries.ListRepositoriesV2(ctx, registry, opt)
		if err != nil {
			return nil, err
		}
		all = append(all, items...)
		if resp == nil || resp.Links == nil {
			return all, nil
		}
		next, err := resp.Links.NextPageToken()
		if err != nil {
			return nil, err
		}
		if next == "" {
			return all, nil
		}
		opt = &godo.TokenListOptions{Token: next, PerPage: 200}
	}
	return nil, errors.New("stopped after 1000 pages; the list does not seem to end")
}

func (g *godoCloud) ListRepositoryTags(ctx context.Context, registry, repository string) ([]*godo.RepositoryTag, error) {
	return paged(func(o *godo.ListOptions) ([]*godo.RepositoryTag, *godo.Response, error) {
		return g.c.Registries.ListRepositoryTags(ctx, registry, repository, o)
	})
}

func (g *godoCloud) RegistryDockerConfig(ctx context.Context, registry string, req *godo.RegistryDockerCredentialsRequest) ([]byte, error) {
	dc, _, err := g.c.Registries.DockerCredentials(ctx, registry, req)
	if err != nil {
		return nil, err
	}
	return dc.DockerConfigJSON, nil
}
