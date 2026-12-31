// Package specsource resolves and loads API specifications for command
// generation. A specification may live on the local filesystem or at an
// http/https URL; remote specs are fetched with the API's inject rules applied
// as request headers and cached under the XDG cache directory with TTL-based
// freshness and HTTP conditional revalidation.
package specsource

import (
	"context"
	"fmt"

	"github.com/mchlumsky/karl/internal/cache"
	"github.com/mchlumsky/karl/internal/config"
	"github.com/mchlumsky/karl/internal/httpclient"
	"github.com/mchlumsky/karl/internal/inject"
	"github.com/mchlumsky/karl/internal/logging"
	"github.com/mchlumsky/karl/internal/spec"
)

// LoadSpecDoc loads the API specification. When the configuration's spec field
// names an http/https URL, the specification is fetched over HTTP with the API's
// inject rules applied as request headers (see karl/internal/inject) and cached
// under the XDG cache directory for the API's CacheTTL (see
// karl/internal/cache): a fresh cached entry is reused instead of fetching
// again. Otherwise the specification is read from the filesystem path.
func LoadSpecDoc(ctx context.Context, source string, api *config.API) (spec.SpecDoc, error) {
	if api != nil && config.IsRemoteSpec(source) {
		data, err := cache.Get(source, api.CacheTTL)
		if err != nil {
			logging.Printf("failed to read the cached spec: %v", err)
		}
		if data == nil {
			data, err = fetchRemoteSpec(ctx, source, api)
			if err != nil {
				return nil, err
			}
		}
		return spec.ParseSpec(ctx, data)
	}
	return spec.LoadSpec(ctx, source)
}

// fetchRemoteSpec fetches a remote specification over HTTP, making the request
// conditional when validators are cached for it: when the server answers
// 304 Not Modified, the cached copy is reused and its freshness refreshed so
// it is fresh for another TTL. The response's validators (ETag, Last-Modified)
// are stored next to the cached bytes so later fetches can be conditional.
func fetchRemoteSpec(ctx context.Context, source string, api *config.API) ([]byte, error) {
	headers, err := inject.Values(ctx, api.Inject)
	if err != nil {
		return nil, err
	}
	sensitive := inject.SensitiveHeaders(api.Inject)

	res, err := httpclient.FetchResourceConditional(source, headers, nil, sensitive, conditionalHeaders(source))
	if err != nil {
		return nil, err
	}
	if res.NotModified {
		// The server confirmed the cached copy is still current. Refresh its
		// freshness so it is reused for another TTL. When no cached copy
		// exists (e.g. the cache directory was cleared but a stale sidecar
		// remained), fall back to fetching it in full.
		if err := cache.Touch(source); err == nil {
			data, err := cache.Get(source, api.CacheTTL)
			if err == nil && data != nil {
				return data, nil
			}
		}
		logging.Printf("the server reported the spec is unmodified, but no cached copy is available; fetching it in full")
		res, err = httpclient.FetchResourceConditional(source, headers, nil, sensitive, nil)
		if err != nil {
			return nil, err
		}
	}
	if err := cache.PutWithMeta(source, res.Body, cache.Meta{ETag: res.ETag, LastModified: res.LastModified}); err != nil {
		logging.Printf("failed to cache the fetched spec: %v", err)
	}
	return res.Body, nil
}

// conditionalHeaders returns the HTTP conditional request headers for source,
// built from the validators cached for it (ETag → If-None-Match,
// Last-Modified → If-Modified-Since). It returns nil when no validators are
// cached, in which case the fetch is unconditional.
func conditionalHeaders(source string) map[string]string {
	meta, err := cache.GetMeta(source)
	if err != nil {
		logging.Printf("failed to read cached spec validators: %v", err)
		return nil
	}
	cond := make(map[string]string, 2)
	if meta.ETag != "" {
		cond["If-None-Match"] = meta.ETag
	}
	if meta.LastModified != "" {
		cond["If-Modified-Since"] = meta.LastModified
	}
	return cond
}

// ResolveSpecPath returns the path of the specification to generate commands
// from, together with the configuration entry of the selected API: the API
// named by apiName when one is given; otherwise the first API declared in
// the configuration. It returns an error when the named API does not exist
// or when no API is declared.
func ResolveSpecPath(cfg *config.Config, apiName string) (string, *config.API, error) {
	if apiName != "" {
		api, err := cfg.LookupAPI(apiName)
		if err != nil {
			return "", nil, err
		}
		return api.Spec, api, nil
	}
	if len(cfg.APIs) > 0 {
		return cfg.APIs[0].Spec, &cfg.APIs[0], nil
	}
	return "", nil, fmt.Errorf("no APIs are declared in the configuration")
}
