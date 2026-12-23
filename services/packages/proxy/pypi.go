// Copyright 2026 The Gitea Authors. All rights reserved.
// SPDX-License-Identifier: MIT

package proxy

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	packages_model "gitea.dev/models/packages"
	user_model "gitea.dev/models/user"
	"gitea.dev/modules/cache"
	"gitea.dev/modules/json"
	"gitea.dev/modules/log"
	packages_module "gitea.dev/modules/packages"
	pypi_module "gitea.dev/modules/packages/pypi"
	"gitea.dev/modules/setting"
	"gitea.dev/modules/util"
	packages_service "gitea.dev/services/packages"
)

const (
	pypiIndexContentType = "application/vnd.pypi.simple.v1+json"
	pypiMaxIndexSize     = 64 * 1024 * 1024
	pypiIndexTimeout     = 10 * time.Second // pip gives up after 15 seconds, the stored files must be listed before
	upstreamDownTTL      = 30               // seconds
)

// PyPIFile is a file which the upstream registry offers
type PyPIFile struct {
	Filename       string
	Version        string
	URL            string
	HashSHA256     string
	RequiresPython string
	Yanked         bool
	YankedReason   string
}

// ListPyPIFiles returns the files of a package, asking the upstream registry at most once per INDEX_TTL
func ListPyPIFiles(ctx context.Context, p *setting.PackagesProxy, packageName string) ([]*PyPIFile, error) {
	packageName = normalizePyPIName(packageName)
	cacheKey := cache.SafeCacheKey("packages-proxy:", p.Name+":"+p.URL+":"+packageName)
	c := cache.GetCache()
	if c != nil {
		var files []*PyPIFile
		if exist, err := c.GetJSON(cacheKey, &files); exist && err == nil {
			return files, nil
		}
	}

	// an installer asks for many packages, it must not wait for the timeout each time
	downKey := cache.SafeCacheKey("packages-proxy-down:", p.Name+":"+p.URL)
	if c != nil {
		if _, isDown := c.Get(downKey); isDown {
			return nil, errors.New("the upstream registry did not respond recently")
		}
	}

	reqCtx, cancel := context.WithTimeout(ctx, pypiIndexTimeout)
	defer cancel()
	resp, err := get(reqCtx, p.URL+url.PathEscape(packageName)+"/", pypiIndexContentType)
	if err != nil {
		if _, isNetworkError := errors.AsType[*url.Error](err); isNetworkError && ctx.Err() == nil && c != nil {
			_ = c.Put(downKey, "1", upstreamDownTTL)
		}
		return nil, err
	}
	defer resp.Body.Close()

	files, err := parsePyPIIndex(resp.Request.URL, packageName, resp.Header.Get("Content-Type"), io.LimitReader(resp.Body, pypiMaxIndexSize))
	if err != nil {
		return nil, err
	}

	if ttl := int64(p.IndexTTL.Seconds()); c != nil && ttl > 0 {
		if err := c.PutJSON(cacheKey, files, ttl); err != nil {
			log.Warn("Unable to cache the index of %s: %v", packageName, err)
		}
	}
	return files, nil
}

// https://packaging.python.org/en/latest/specifications/simple-repository-api/#json-based-simple-api-for-python-package-indexes
func parsePyPIIndex(indexURL *url.URL, packageName, contentType string, r io.Reader) ([]*PyPIFile, error) {
	if mediaType, _, _ := strings.Cut(contentType, ";"); strings.TrimSpace(mediaType) != pypiIndexContentType {
		return nil, fmt.Errorf("%s does not support the JSON index, it responded with %q", indexURL.Redacted(), contentType)
	}

	var index struct {
		Files []struct {
			Filename       string            `json:"filename"`
			URL            string            `json:"url"`
			Hashes         map[string]string `json:"hashes"`
			RequiresPython string            `json:"requires-python"`
			Yanked         any               `json:"yanked"` // a bool or the reason
		} `json:"files"`
	}
	if err := json.NewDecoder(r).Decode(&index); err != nil {
		return nil, err
	}

	files := make([]*PyPIFile, 0, len(index.Files))
	for _, f := range index.Files {
		version := pypiVersionFromFilename(packageName, f.Filename)
		fileURL, err := indexURL.Parse(f.URL)
		// files without hash can't be verified, old formats without a version in the filename aren't used by any installer
		if err != nil || (fileURL.Scheme != "http" && fileURL.Scheme != "https") || version == "" || f.Hashes["sha256"] == "" {
			continue
		}
		reason, hasReason := f.Yanked.(string)
		yanked, _ := f.Yanked.(bool)
		files = append(files, &PyPIFile{
			Filename:       f.Filename,
			Version:        version,
			URL:            fileURL.String(),
			HashSHA256:     f.Hashes["sha256"],
			RequiresPython: f.RequiresPython,
			Yanked:         yanked || hasReason,
			YankedReason:   reason,
		})
	}
	return files, nil
}

// normalizePyPIName follows https://packaging.python.org/en/latest/specifications/name-normalization/
func normalizePyPIName(name string) string {
	parts := strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return r == '-' || r == '_' || r == '.' })
	return strings.Join(parts, "-")
}

func pypiVersionFromFilename(packageName, filename string) string {
	if strings.ContainsAny(filename, `/\`) {
		return ""
	}
	if name, ok := strings.CutSuffix(filename, ".whl"); ok {
		if parts := strings.Split(name, "-"); len(parts) >= 5 && normalizePyPIName(parts[0]) == packageName {
			return parts[1]
		}
		return ""
	}
	for _, ext := range []string{".tar.gz", ".zip", ".tar.bz2", ".tgz"} {
		if name, ok := strings.CutSuffix(filename, ext); ok {
			for i, r := range name { // the names of old files can contain "-" too
				if r == '-' && normalizePyPIName(name[:i]) == packageName {
					return name[i+1:]
				}
			}
		}
	}
	return ""
}

// PyPIDownload is a running download from the upstream registry
type PyPIDownload struct {
	file        *PyPIFile
	packageName string
	resp        *http.Response
}

// OpenPyPIFile starts the download of a file which the upstream registry lists
func OpenPyPIFile(ctx context.Context, p *setting.PackagesProxy, packageName, version, filename string) (*PyPIDownload, error) {
	files, err := ListPyPIFiles(ctx, p, packageName)
	if err != nil {
		return nil, err
	}
	for _, file := range files {
		if file.Filename == filename && file.Version == version {
			resp, err := get(ctx, file.URL, "") //nolint:bodyclose // closed by PyPIDownload.Close
			if err != nil {
				return nil, err
			}
			return &PyPIDownload{file: file, packageName: packageName, resp: resp}, nil
		}
	}
	return nil, util.NewNotExistErrorf("the upstream registry does not list %s", filename)
}

// Size returns nil if the upstream registry doesn't tell the size
func (d *PyPIDownload) Size() *int64 {
	if d.resp.ContentLength < 0 {
		return nil
	}
	return &d.resp.ContentLength
}

func (d *PyPIDownload) Close() error {
	return d.resp.Body.Close()
}

// SendAndStore writes the file to w and then adds it to the packages of the owner if it is what the index promised.
// The last byte is only sent if the hash is correct, so a client never gets a complete file with wrong content.
func (d *PyPIDownload) SendAndStore(ctx context.Context, w http.ResponseWriter, owner *user_model.User) error {
	buf, err := packages_module.NewHashedBuffer()
	if err != nil {
		return err
	}
	defer buf.Close()

	var sent int64
	if d.resp.ContentLength > 0 { // a client can not detect an incomplete file if the size is unknown
		if sent, err = io.CopyN(io.MultiWriter(buf, w), d.resp.Body, d.resp.ContentLength-1); err != nil {
			return err
		}
	}
	if _, err := io.Copy(buf, d.resp.Body); err != nil {
		return err
	}
	if _, _, hashSHA256, _ := buf.Sums(); !strings.EqualFold(hex.EncodeToString(hashSHA256), d.file.HashSHA256) {
		return fmt.Errorf("the hash of %s is %x instead of %s", d.file.Filename, hashSHA256, d.file.HashSHA256)
	}
	if _, err := buf.Seek(sent, io.SeekStart); err != nil {
		return err
	}
	if _, err := io.Copy(w, buf); err != nil {
		return err
	}
	if _, err := buf.Seek(0, io.SeekStart); err != nil {
		return err
	}

	_, _, err = packages_service.CreatePackageOrAddFileToExisting(ctx,
		&packages_service.PackageCreationInfo{
			PackageInfo: packages_service.PackageInfo{
				Owner:       owner,
				PackageType: packages_model.TypePyPI,
				Name:        d.packageName,
				Version:     d.file.Version,
			},
			Creator:  owner,
			Metadata: &pypi_module.Metadata{RequiresPython: d.file.RequiresPython},
		},
		&packages_service.PackageFileCreationInfo{
			PackageFileInfo: packages_service.PackageFileInfo{Filename: d.file.Filename},
			Creator:         owner,
			Data:            buf,
			IsLead:          true,
		},
	)
	switch {
	case errors.Is(err, packages_model.ErrDuplicatePackageFile): // stored by a simultaneous request
		return nil
	case errors.Is(err, packages_service.ErrQuotaTotalCount), errors.Is(err, packages_service.ErrQuotaTypeSize), errors.Is(err, packages_service.ErrQuotaTotalSize):
		log.Warn("Package proxy did not store %s: %v", d.file.Filename, err)
		return nil
	}
	return err
}
