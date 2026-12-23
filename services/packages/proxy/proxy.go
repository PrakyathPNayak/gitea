// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package proxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/egress"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
)

var httpClient = sync.OnceValue(func() *http.Client {
	transport := egress.NewSecurityPolicy("packages-proxy").NewHTTPTransport()
	transport.ResponseHeaderTimeout = 10 * time.Second
	return &http.Client{Transport: transport}
})

// Find returns the proxy which provides the packages of the owner, nil if there is none
func Find(owner *user_model.User, packageType packages_model.Type) *setting.PackagesProxy {
	for _, p := range setting.Packages.Proxies {
		if p.Type == string(packageType) && strings.EqualFold(p.Owner, owner.Name) {
			return p
		}
	}
	return nil
}

func get(ctx context.Context, url, accept string) (*http.Response, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "Gitea "+setting.AppVer)
	if accept != "" {
		req.Header.Set("Accept", accept)
	} else {
		req.Header.Set("Accept-Encoding", "identity") // a transparently decompressed file would not match its hash
	}
	resp, err := httpClient().Do(req)
	if err != nil {
		return nil, err
	}
	switch resp.StatusCode {
	case http.StatusOK:
		return resp, nil
	case http.StatusNotFound, http.StatusGone:
		_ = resp.Body.Close()
		return nil, util.NewNotExistErrorf("%s does not exist", req.URL.Redacted())
	default:
		_ = resp.Body.Close()
		return nil, fmt.Errorf("%s responded with %s", req.URL.Redacted(), resp.Status)
	}
}
