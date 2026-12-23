// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package integration

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"gitea.dev/models/packages"
	"gitea.dev/models/unittest"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/test"
	"gitea.dev/tests"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPackagePyPIProxy(t *testing.T) {
	defer tests.PrepareTestEnv(t)()

	var available, removed atomic.Bool
	var downloads atomic.Int32
	available.Store(true)

	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case !available.Load():
			w.WriteHeader(http.StatusServiceUnavailable)
		case removed.Load():
			w.WriteHeader(http.StatusNotFound)
		case r.URL.Path == "/simple/my-pkg/":
			w.Header().Set("Content-Type", "application/vnd.pypi.simple.v1+json")
			_, _ = fmt.Fprintf(w, `{"files":[
				{"filename":"my_pkg-1.0.tar.gz","url":"/files/good","hashes":{"sha256":"%[1]x"},"requires-python":">=3.9"},
				{"filename":"my_pkg-2.0.tar.gz","url":"/files/tampered","hashes":{"sha256":"%[2]x"},"yanked":"broken"},
				{"filename":"my_pkg-3.0.tar.gz","url":"/files/tampered-chunked","hashes":{"sha256":"%[2]x"}}
			]}`, sha256.Sum256([]byte("good")), sha256.Sum256([]byte("original")))
		case r.URL.Path == "/files/good" || r.URL.Path == "/files/tampered":
			downloads.Add(1)
			_, _ = w.Write([]byte(r.URL.Path[len("/files/"):]))
		case r.URL.Path == "/files/tampered-chunked":
			_, _ = w.Write([]byte("tampered"))
			_ = http.NewResponseController(w).Flush() // the size is not sent
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer upstream.Close()

	user := unittest.AssertExistsAndLoadBean(t, &user_model.User{ID: 2})
	defer test.MockVariableValue(&setting.Security.AllowedHostList, "loopback")()
	defer test.MockVariableValue(&setting.Packages.Proxies, []*setting.PackagesProxy{
		{Name: "test", Type: "pypi", Owner: user.Name, URL: upstream.URL + "/simple/"}, // no TTL, so the index is never cached
	})()

	root := fmt.Sprintf("/api/packages/%s/pypi", user.Name)
	get := func(t *testing.T, path string, status int) *httptest.ResponseRecorder {
		return MakeRequest(t, NewRequest(t, "GET", root+path).AddBasicAuth(user.Name), status)
	}

	t.Run("Index", func(t *testing.T) {
		body := get(t, "/simple/My.Pkg", http.StatusOK).Body.String()
		assert.Contains(t, body, fmt.Sprintf(`%s/files/my-pkg/1.0/my_pkg-1.0.tar.gz#sha256=%x" data-requires-python="&gt;=3.9">`, root, sha256.Sum256([]byte("good"))))
		assert.Contains(t, body, `data-yanked="broken"`)

		get(t, "/simple/unknown", http.StatusNotFound)
	})

	t.Run("Download", func(t *testing.T) {
		for range 2 {
			assert.Equal(t, "good", get(t, "/files/my-pkg/1.0/my_pkg-1.0.tar.gz", http.StatusOK).Body.String())
		}
		assert.EqualValues(t, 1, downloads.Load(), "the second download is served from storage")

		get(t, "/files/my-pkg/9.0/my_pkg-9.0.tar.gz", http.StatusNotFound)
	})

	t.Run("TamperedFileIsNotStored", func(t *testing.T) {
		resp := get(t, "/files/my-pkg/2.0/my_pkg-2.0.tar.gz", http.StatusOK)
		assert.Equal(t, "tampere", resp.Body.String(), "the client must not get the complete file")
		assert.Equal(t, "8", resp.Header().Get("Content-Length"))

		resp = get(t, "/files/my-pkg/3.0/my_pkg-3.0.tar.gz", http.StatusBadGateway)
		assert.NotContains(t, resp.Body.String(), "tampered")

		pvs, err := packages.GetVersionsByPackageType(t.Context(), user.ID, packages.TypePyPI)
		require.NoError(t, err)
		require.Len(t, pvs, 1)
		assert.Equal(t, "1.0", pvs[0].Version)
	})

	t.Run("UpstreamUnavailable", func(t *testing.T) {
		available.Store(false)
		defer available.Store(true)

		body := get(t, "/simple/my-pkg", http.StatusOK).Body.String()
		assert.Contains(t, body, "my_pkg-1.0.tar.gz")
		assert.NotContains(t, body, "my_pkg-2.0.tar.gz")
		get(t, "/files/my-pkg/1.0/my_pkg-1.0.tar.gz", http.StatusOK)
		get(t, "/files/my-pkg/2.0/my_pkg-2.0.tar.gz", http.StatusBadGateway)
		get(t, "/simple/other", http.StatusBadGateway)
	})

	t.Run("RemovedFromUpstream", func(t *testing.T) {
		removed.Store(true)
		defer removed.Store(false)

		assert.Contains(t, get(t, "/simple/my-pkg", http.StatusOK).Body.String(), "my_pkg-1.0.tar.gz")
		get(t, "/files/my-pkg/1.0/my_pkg-1.0.tar.gz", http.StatusOK)
	})

	t.Run("UploadIsRejected", func(t *testing.T) {
		req := NewRequestWithBody(t, "POST", root, &bytes.Buffer{}).AddBasicAuth(user.Name)
		assert.Contains(t, MakeRequest(t, req, http.StatusForbidden).Body.String(), "read-only")
	})
}
