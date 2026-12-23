// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package proxy

import (
	"net/url"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPyPIVersionFromFilename(t *testing.T) {
	for filename, version := range map[string]string{
		"my_pkg-1.0-py3-none-any.whl":                       "1.0",
		"My.Pkg-1!2.0+cu121-1-cp312-cp312-linux_x86_64.whl": "1!2.0+cu121",
		"my_pkg-1.0.tar.gz":                                 "1.0",
		"my-pkg-1.0-beta.zip":                               "1.0-beta",
		"my_pkg_extra-1.0.tar.gz":                           "",
		"other-1.0-py3-none-any.whl":                        "",
		"my_pkg-1.0-py2.7.egg":                              "",
		"my_pkg-../1.0.tar.gz":                              "",
	} {
		assert.Equal(t, version, pypiVersionFromFilename("my-pkg", filename), filename)
	}
}

func TestParsePyPIIndex(t *testing.T) {
	indexURL, _ := url.Parse("https://upstream.example/simple/my-pkg/")
	files, err := parsePyPIIndex(indexURL, "my-pkg", pypiIndexContentType+"; charset=utf-8", strings.NewReader(`{"files":[
		{"filename":"my_pkg-1.0.tar.gz","url":"../../files/my_pkg-1.0.tar.gz","hashes":{"sha256":"aa"},"yanked":false},
		{"filename":"my_pkg-2.0.tar.gz","url":"https://cdn.example/my_pkg-2.0.tar.gz","hashes":{"sha256":"bb"},"requires-python":">=3.9","yanked":"broken"},
		{"filename":"my_pkg-3.0.tar.gz","url":"my_pkg-3.0.tar.gz","hashes":{}},
		{"filename":"my_pkg-4.0.tar.gz","url":"file:///etc/passwd","hashes":{"sha256":"cc"}}
	]}`))
	require.NoError(t, err)
	assert.Equal(t, []*PyPIFile{
		{Filename: "my_pkg-1.0.tar.gz", Version: "1.0", URL: "https://upstream.example/files/my_pkg-1.0.tar.gz", HashSHA256: "aa"},
		{Filename: "my_pkg-2.0.tar.gz", Version: "2.0", URL: "https://cdn.example/my_pkg-2.0.tar.gz", HashSHA256: "bb", RequiresPython: ">=3.9", Yanked: true, YankedReason: "broken"},
	}, files)

	_, err = parsePyPIIndex(indexURL, "my-pkg", "text/html", strings.NewReader("<html>"))
	assert.ErrorContains(t, err, "does not support the JSON index")
}
