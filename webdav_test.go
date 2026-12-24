// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package webdav

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// createLockBody comes from the example in Section 9.10.7.
const createLockBody = `<?xml version="1.0" encoding="utf-8" ?>
	<D:lockinfo xmlns:D='DAV:'>
		<D:lockscope><D:exclusive/></D:lockscope>
		<D:locktype><D:write/></D:locktype>
		<D:owner>
			<D:href>http://example.org/~ejw/contact.html</D:href>
		</D:owner>
	</D:lockinfo>
`

// TODO: add tests to check XML responses with the expected prefix path
func TestPrefix(t *testing.T) {
	const dst, blah = "Destination", "blah blah blah"

	do := func(method, urlStr string, body string, wantStatusCode int, headers ...string) (http.Header, error) {
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, urlStr, bodyReader)
		if err != nil {
			return nil, err
		}
		for len(headers) >= 2 {
			req.Header.Add(headers[0], headers[1])
			headers = headers[2:]
		}
		res, err := http.DefaultTransport.RoundTrip(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()
		if res.StatusCode != wantStatusCode {
			return nil, fmt.Errorf("got status code %d, want %d", res.StatusCode, wantStatusCode)
		}
		return res.Header, nil
	}

	prefixes := []string{
		"/",
		"/a/",
		"/a/b/",
		"/a/b/c/",
	}
	ctx := context.Background()
	for _, prefix := range prefixes {
		fs := NewMemFS()
		h := &Handler{
			FileSystem: fs,
			LockSystem: NewMemLS(),
		}
		mux := http.NewServeMux()
		if prefix != "/" {
			h.Prefix = prefix
		}
		mux.Handle(prefix, h)
		srv := httptest.NewServer(mux)
		defer srv.Close()

		// The script is:
		//	MKCOL /a
		//	MKCOL /a/b
		//	PUT   /a/b/c
		//	COPY  /a/b/c /a/b/d
		//	MKCOL /a/b/e
		//	MOVE  /a/b/d /a/b/e/f
		//	LOCK  /a/b/e/g
		//	PUT   /a/b/e/g
		// which should yield the (possibly stripped) filenames /a/b/c,
		// /a/b/e/f and /a/b/e/g, plus their parent directories.

		wantA := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusMovedPermanently,
			"/a/b/":   http.StatusNotFound,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if _, err := do("MKCOL", srv.URL+"/a", "", wantA); err != nil {
			t.Errorf("prefix=%-9q MKCOL /a: %v", prefix, err)
			continue
		}

		wantB := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusMovedPermanently,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if _, err := do("MKCOL", srv.URL+"/a/b", "", wantB); err != nil {
			t.Errorf("prefix=%-9q MKCOL /a/b: %v", prefix, err)
			continue
		}

		wantC := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusMovedPermanently,
		}[prefix]
		if _, err := do("PUT", srv.URL+"/a/b/c", blah, wantC); err != nil {
			t.Errorf("prefix=%-9q PUT /a/b/c: %v", prefix, err)
			continue
		}

		wantD := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusMovedPermanently,
		}[prefix]
		if _, err := do("COPY", srv.URL+"/a/b/c", "", wantD, dst, srv.URL+"/a/b/d"); err != nil {
			t.Errorf("prefix=%-9q COPY /a/b/c /a/b/d: %v", prefix, err)
			continue
		}

		wantE := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if _, err := do("MKCOL", srv.URL+"/a/b/e", "", wantE); err != nil {
			t.Errorf("prefix=%-9q MKCOL /a/b/e: %v", prefix, err)
			continue
		}

		wantF := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if _, err := do("MOVE", srv.URL+"/a/b/d", "", wantF, dst, srv.URL+"/a/b/e/f"); err != nil {
			t.Errorf("prefix=%-9q MOVE /a/b/d /a/b/e/f: %v", prefix, err)
			continue
		}

		var lockToken string
		wantG := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if h, err := do("LOCK", srv.URL+"/a/b/e/g", createLockBody, wantG); err != nil {
			t.Errorf("prefix=%-9q LOCK /a/b/e/g: %v", prefix, err)
			continue
		} else {
			lockToken = h.Get("Lock-Token")
		}

		ifHeader := fmt.Sprintf("<%s/a/b/e/g> (%s)", srv.URL, lockToken)
		wantH := map[string]int{
			"/":       http.StatusCreated,
			"/a/":     http.StatusCreated,
			"/a/b/":   http.StatusCreated,
			"/a/b/c/": http.StatusNotFound,
		}[prefix]
		if _, err := do("PUT", srv.URL+"/a/b/e/g", blah, wantH, "If", ifHeader); err != nil {
			t.Errorf("prefix=%-9q PUT /a/b/e/g: %v", prefix, err)
			continue
		}

		got, err := find(ctx, nil, fs, "/")
		if err != nil {
			t.Errorf("prefix=%-9q find: %v", prefix, err)
			continue
		}
		sort.Strings(got)
		want := map[string][]string{
			"/":       {"/", "/a", "/a/b", "/a/b/c", "/a/b/e", "/a/b/e/f", "/a/b/e/g"},
			"/a/":     {"/", "/b", "/b/c", "/b/e", "/b/e/f", "/b/e/g"},
			"/a/b/":   {"/", "/c", "/e", "/e/f", "/e/g"},
			"/a/b/c/": {"/"},
		}[prefix]
		if !reflect.DeepEqual(got, want) {
			t.Errorf("prefix=%-9q find:\ngot  %v\nwant %v", prefix, got, want)
			continue
		}
	}
}

func TestEscapeXML(t *testing.T) {
	// These test cases aren't exhaustive, and there is more than one way to
	// escape e.g. a quot (as "&#34;" or "&quot;") or an apos. We presume that
	// the encoding/xml package tests xml.EscapeText more thoroughly. This test
	// here is just a sanity check for this package's escapeXML function, and
	// its attempt to provide a fast path (and avoid a bytes.Buffer allocation)
	// when escaping filenames is obviously a no-op.
	testCases := map[string]string{
		"":              "",
		" ":             " ",
		"&":             "&amp;",
		"*":             "*",
		"+":             "+",
		",":             ",",
		"-":             "-",
		".":             ".",
		"/":             "/",
		"0":             "0",
		"9":             "9",
		":":             ":",
		"<":             "&lt;",
		">":             "&gt;",
		"A":             "A",
		"_":             "_",
		"a":             "a",
		"~":             "~",
		"\u0201":        "\u0201",
		"&amp;":         "&amp;amp;",
		"foo&<b/ar>baz": "foo&amp;&lt;b/ar&gt;baz",
	}

	for in, want := range testCases {
		if got := escapeXML(in); got != want {
			t.Errorf("in=%q: got %q, want %q", in, got, want)
		}
	}
}

func TestFilenameEscape(t *testing.T) {
	hrefRe := regexp.MustCompile(`<D:href>([^<]*)</D:href>`)
	displayNameRe := regexp.MustCompile(`<D:displayname>([^<]*)</D:displayname>`)
	do := func(method, urlStr string) (string, string, error) {
		req, err := http.NewRequest(method, urlStr, nil)
		if err != nil {
			return "", "", err
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return "", "", err
		}
		defer res.Body.Close()

		b, err := io.ReadAll(res.Body)
		if err != nil {
			return "", "", err
		}
		hrefMatch := hrefRe.FindStringSubmatch(string(b))
		if len(hrefMatch) != 2 {
			return "", "", errors.New("D:href not found")
		}
		displayNameMatch := displayNameRe.FindStringSubmatch(string(b))
		if len(displayNameMatch) != 2 {
			return "", "", errors.New("D:displayname not found")
		}

		return hrefMatch[1], displayNameMatch[1], nil
	}

	testCases := []struct {
		name, wantHref, wantDisplayName string
	}{{
		name:            `/foo%bar`,
		wantHref:        `/foo%25bar`,
		wantDisplayName: `foo%bar`,
	}, {
		name:            `/こんにちわ世界`,
		wantHref:        `/%E3%81%93%E3%82%93%E3%81%AB%E3%81%A1%E3%82%8F%E4%B8%96%E7%95%8C`,
		wantDisplayName: `こんにちわ世界`,
	}, {
		name:            `/Program Files/`,
		wantHref:        `/Program%20Files/`,
		wantDisplayName: `Program Files`,
	}, {
		name:            `/go+lang`,
		wantHref:        `/go+lang`,
		wantDisplayName: `go+lang`,
	}, {
		name:            `/go&lang`,
		wantHref:        `/go&amp;lang`,
		wantDisplayName: `go&amp;lang`,
	}, {
		name:            `/go<lang`,
		wantHref:        `/go%3Clang`,
		wantDisplayName: `go&lt;lang`,
	}, {
		name:            `/`,
		wantHref:        `/`,
		wantDisplayName: ``,
	}}
	ctx := context.Background()
	fs := NewMemFS()
	for _, tc := range testCases {
		if tc.name != "/" {
			if strings.HasSuffix(tc.name, "/") {
				if err := fs.Mkdir(ctx, tc.name, 0755); err != nil {
					t.Fatalf("name=%q: Mkdir: %v", tc.name, err)
				}
			} else {
				f, err := fs.OpenFile(ctx, tc.name, os.O_CREATE, 0644)
				if err != nil {
					t.Fatalf("name=%q: OpenFile: %v", tc.name, err)
				}
				f.Close()
			}
		}
	}

	srv := httptest.NewServer(&Handler{
		FileSystem: fs,
		LockSystem: NewMemLS(),
	})
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range testCases {
		u.Path = tc.name
		gotHref, gotDisplayName, err := do("PROPFIND", u.String())
		if err != nil {
			t.Errorf("name=%q: PROPFIND: %v", tc.name, err)
			continue
		}
		if gotHref != tc.wantHref {
			t.Errorf("name=%q: got href %q, want %q", tc.name, gotHref, tc.wantHref)
		}
		if gotDisplayName != tc.wantDisplayName {
			t.Errorf("name=%q: got dispayname %q, want %q", tc.name, gotDisplayName, tc.wantDisplayName)
		}
	}
}

func TestDelete(t *testing.T) {
	do := func(method, urlStr, body string, expectedCode int, headers ...string) (http.Header, error) {
		var bodyReader io.Reader
		if body != "" {
			bodyReader = strings.NewReader(body)
		}
		req, err := http.NewRequest(method, urlStr, bodyReader)
		if err != nil {
			return nil, err
		}

		for len(headers) >= 2 {
			req.Header.Add(headers[0], headers[1])
			headers = headers[2:]
		}

		res, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer res.Body.Close()

		_, err = io.ReadAll(res.Body)
		if err != nil {
			return res.Header, err
		}
		if res.StatusCode != expectedCode {
			return nil, fmt.Errorf("%q path=%q: got status %d, want %d", method, urlStr, res.StatusCode, expectedCode)

		}
		return res.Header, nil
	}

	testCases := []struct {
		path           string
		lock, recreate bool
	}{{
		path: `/file`,
	}, {
		path:     `/file`,
		recreate: true,
	}, {
		// This reproduces https://github.com/golang/go/issues/42839
		path:     `/something_else`,
		lock:     true,
		recreate: true,
	}}

	srv := httptest.NewServer(&Handler{
		FileSystem: NewMemFS(),
		LockSystem: NewMemLS(),
	})
	defer srv.Close()

	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	// Runs through the following logic:
	// Create File
	// If locking, lock file
	// Delete file
	// Check that file is gone
	// If recreating, recreate file
	for _, tc := range testCases {
		u.Path = tc.path
		_, err := do("PUT", u.String(), "content", http.StatusCreated)
		if err != nil {
			t.Errorf("Initial create: %v", err)
			continue
		}

		headers := []string{}
		if tc.lock {
			hdrs, err := do("LOCK", u.String(), createLockBody, http.StatusOK)
			if err != nil {
				t.Errorf("Lock: %v", err)
				continue
			}

			lockToken := hdrs.Get("Lock-Token")
			if lockToken != "" {
				ifHeader := fmt.Sprintf("<%s%s> (%s)", srv.URL, tc.path, lockToken)
				headers = append(headers, "If", ifHeader)
			}
		}

		_, err = do("DELETE", u.String(), "", http.StatusNoContent, headers...)
		if err != nil {
			t.Errorf("Delete: %v", err)
			continue
		}

		_, err = do("GET", u.String(), "", http.StatusNotFound)
		if err != nil {
			t.Errorf("Get: %v", err)
			continue
		}

		if tc.recreate {
			_, err := do("PUT", u.String(), "content", http.StatusCreated)
			if err != nil {
				t.Errorf("Second create: %v", err)
				continue
			}
		}
	}
}

type validatingFS struct {
	FileSystem
	calls []string
}

func (fs *validatingFS) ValidateCopyMove(_ context.Context, src, dst string, isMove bool) error {
	fs.calls = append(fs.calls, fmt.Sprintf("%s %s %t", src, dst, isMove))
	if dst == "/denied" {
		return errors.New("denied")
	}
	return nil
}

func TestCopyMoveValidator(t *testing.T) {
	fs := &validatingFS{FileSystem: NewMemFS()}
	srv := httptest.NewServer(&Handler{
		FileSystem: fs,
		LockSystem: NewMemLS(),
	})
	defer srv.Close()

	do := func(method, urlStr string, headers ...string) int {
		req, err := http.NewRequest(method, srv.URL+urlStr, strings.NewReader("content"))
		if err != nil {
			t.Fatal(err)
		}
		for len(headers) >= 2 {
			req.Header.Add(headers[0], headers[1])
			headers = headers[2:]
		}
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		_, _ = io.ReadAll(res.Body)
		return res.StatusCode
	}

	if got := do("PUT", "/a"); got != http.StatusCreated {
		t.Fatalf("PUT: got %d", got)
	}
	if got := do("COPY", "/a", "Destination", srv.URL+"/denied"); got != http.StatusForbidden {
		t.Errorf("COPY refused: got %d, want %d", got, http.StatusForbidden)
	}
	if got := do("MOVE", "/a", "Destination", srv.URL+"/denied"); got != http.StatusForbidden {
		t.Errorf("MOVE refused: got %d, want %d", got, http.StatusForbidden)
	}
	if _, err := fs.Stat(context.Background(), "/denied"); !os.IsNotExist(err) {
		t.Errorf("a refused destination must not exist, stat error: %v", err)
	}
	if got := do("COPY", "/a", "Destination", srv.URL+"/b"); got != http.StatusCreated {
		t.Errorf("COPY: got %d, want %d", got, http.StatusCreated)
	}
	if got := do("MOVE", "/a", "Destination", srv.URL+"/c"); got != http.StatusCreated {
		t.Errorf("MOVE: got %d, want %d", got, http.StatusCreated)
	}
	want := []string{"/a /denied false", "/a /denied true", "/a /b false", "/a /c true"}
	if !reflect.DeepEqual(fs.calls, want) {
		t.Errorf("calls: got %v, want %v", fs.calls, want)
	}
}

func TestCopyMoveStatus(t *testing.T) {
	ctx := context.Background()
	testCases := []struct {
		method, src, dst, overwrite string
		wantStatus                  int
		wantFiles                   string
	}{
		{"MOVE", "/a", "/new", "", http.StatusCreated, "/ /b /dir /dir/f /new"},
		{"MOVE", "/a", "/b", "", http.StatusNoContent, "/ /b /dir /dir/f"},
		{"MOVE", "/a", "/b", "T", http.StatusNoContent, "/ /b /dir /dir/f"},
		{"MOVE", "/a", "/b", "F", http.StatusPreconditionFailed, "/ /a /b /dir /dir/f"},
		{"MOVE", "/a", "/b", "f", http.StatusPreconditionFailed, "/ /a /b /dir /dir/f"},
		{"MOVE", "/a", "/dir", "", http.StatusNoContent, "/ /b /dir"},
		{"MOVE", "/a", "/dir", "F", http.StatusPreconditionFailed, "/ /a /b /dir /dir/f"},
		{"MOVE", "/a", "/missing/a", "", http.StatusForbidden, "/ /a /b /dir /dir/f"},
		{"MOVE", "/missing", "/b", "", http.StatusNotFound, "/ /a /b /dir /dir/f"},
		{"MOVE", "/missing", "/new", "", http.StatusNotFound, "/ /a /b /dir /dir/f"},
		{"COPY", "/a", "/dir", "", http.StatusNoContent, "/ /a /b /dir"},
		{"COPY", "/a", "/dir", "F", http.StatusPreconditionFailed, "/ /a /b /dir /dir/f"},
		{"COPY", "/a", "/dir", "f", http.StatusPreconditionFailed, "/ /a /b /dir /dir/f"},
	}
	for _, tc := range testCases {
		name := fmt.Sprintf("%s %s %s Overwrite=%q", tc.method, tc.src, tc.dst, tc.overwrite)
		fs, err := buildTestFS([]string{"mkdir /dir", "touch /a", "touch /b", "touch /dir/f"})
		if err != nil {
			t.Fatalf("%s: cannot create test filesystem: %v", name, err)
		}
		h := &Handler{
			FileSystem: fs,
			LockSystem: NewMemLS(),
		}
		req := httptest.NewRequest(tc.method, tc.src, nil)
		req.Header.Set("Destination", tc.dst)
		if tc.overwrite != "" {
			req.Header.Set("Overwrite", tc.overwrite)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != tc.wantStatus {
			t.Errorf("%s: got status %d, want %d", name, rec.Code, tc.wantStatus)
		}
		files, err := find(ctx, nil, fs, "/")
		if err != nil {
			t.Fatalf("%s: find: %v", name, err)
		}
		sort.Strings(files)
		if got := strings.Join(files, " "); got != tc.wantFiles {
			t.Errorf("%s: got files %s, want %s", name, got, tc.wantFiles)
		}
	}
}

func TestCopyMoveOverwriteHeader(t *testing.T) {
	ctx := context.Background()
	const unchanged = "/ /a /b"
	testCases := []struct {
		overwrite  []string
		wantStatus int
		wantFiles  map[string]string
	}{
		{nil, http.StatusNoContent, map[string]string{"MOVE": "/ /b"}},
		{[]string{"T"}, http.StatusNoContent, map[string]string{"MOVE": "/ /b"}},
		{[]string{"t"}, http.StatusNoContent, map[string]string{"MOVE": "/ /b"}},
		{[]string{"F"}, http.StatusPreconditionFailed, nil},
		{[]string{"f"}, http.StatusPreconditionFailed, nil},
		{[]string{""}, http.StatusBadRequest, nil},
		{[]string{"false"}, http.StatusBadRequest, nil},
		{[]string{"true"}, http.StatusBadRequest, nil},
		{[]string{"0"}, http.StatusBadRequest, nil},
		{[]string{"TF"}, http.StatusBadRequest, nil},
		{[]string{"F", "T"}, http.StatusBadRequest, nil},
		{[]string{"T", "T"}, http.StatusBadRequest, nil},
	}
	for _, method := range []string{"COPY", "MOVE"} {
		for _, tc := range testCases {
			name := fmt.Sprintf("%s Overwrite=%q", method, tc.overwrite)
			fs, err := buildTestFS([]string{"touch /a", "touch /b"})
			if err != nil {
				t.Fatalf("%s: cannot create test filesystem: %v", name, err)
			}
			h := &Handler{
				FileSystem: fs,
				LockSystem: NewMemLS(),
			}
			req := httptest.NewRequest(method, "/a", nil)
			req.Header.Set("Destination", "/b")
			for _, v := range tc.overwrite {
				req.Header.Add("Overwrite", v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if rec.Code != tc.wantStatus {
				t.Errorf("%s: got status %d, want %d", name, rec.Code, tc.wantStatus)
			}
			wantFiles := unchanged
			if files, ok := tc.wantFiles[method]; ok {
				wantFiles = files
			}
			files, err := find(ctx, nil, fs, "/")
			if err != nil {
				t.Fatalf("%s: find: %v", name, err)
			}
			sort.Strings(files)
			if got := strings.Join(files, " "); got != wantFiles {
				t.Errorf("%s: got files %s, want %s", name, got, wantFiles)
			}
		}
	}
}

type dirCreatingFS struct {
	FileSystem
	calls []string
}

func (fs *dirCreatingFS) CreateCopyDir(ctx context.Context, srcRoot, dstRoot, srcDir, dstDir string, perm os.FileMode) error {
	fs.calls = append(fs.calls, fmt.Sprintf("%s %s %s %s", srcRoot, dstRoot, srcDir, dstDir))
	if srcDir == "/src/denied" {
		return errors.New("denied")
	}
	return fs.Mkdir(ctx, dstDir, perm)
}

func TestCopyDirCreator(t *testing.T) {
	ctx := context.Background()
	fs := &dirCreatingFS{FileSystem: NewMemFS()}
	for _, dir := range []string{"/src", "/src/a", "/src/a/b"} {
		if err := fs.Mkdir(ctx, dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if status, err := copyFiles(ctx, fs, "/src", "/dst", true, infiniteDepth, 0); err != nil {
		t.Fatalf("copy: status %d, err %v", status, err)
	}
	want := []string{"/src /dst /src/a /dst/a", "/src /dst /src/a/b /dst/a/b"}
	if !reflect.DeepEqual(fs.calls, want) {
		t.Errorf("calls: got %v, want %v", fs.calls, want)
	}
	if _, err := fs.Stat(ctx, "/dst/a/b"); err != nil {
		t.Errorf("copied directory: %v", err)
	}
	if err := fs.Mkdir(ctx, "/src/denied", 0o755); err != nil {
		t.Fatal(err)
	}
	if status, err := copyFiles(ctx, fs, "/src", "/dst2", true, infiniteDepth, 0); err == nil || status != http.StatusForbidden {
		t.Errorf("refused copy: status %d, err %v", status, err)
	}
}

type transferErrorFile struct {
	File
	errs *[]error
}

func (f *transferErrorFile) TransferError(err error) {
	*f.errs = append(*f.errs, err)
}

type transferErrorFS struct {
	FileSystem
	errs []error
}

func (fs *transferErrorFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (File, error) {
	f, err := fs.FileSystem.OpenFile(ctx, name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &transferErrorFile{File: f, errs: &fs.errs}, nil
}

type failingWriter struct {
	*httptest.ResponseRecorder
	remaining int
}

func (w *failingWriter) Write(p []byte) (int, error) {
	if len(p) > w.remaining {
		return 0, errors.New("client connection lost")
	}
	w.remaining -= len(p)
	return w.ResponseRecorder.Write(p)
}

type copyErrorFile struct {
	File
	fs   *copyErrorFS
	name string
}

func (f *copyErrorFile) Read(p []byte) (int, error) {
	n, err := f.File.Read(p)
	if err == io.EOF && f.fs.readErr != nil {
		err = f.fs.readErr
	}
	return n, err
}

func (f *copyErrorFile) Write(p []byte) (int, error) {
	if f.fs.writeErr != nil {
		return 0, f.fs.writeErr
	}
	return f.File.Write(p)
}

func (f *copyErrorFile) TransferError(err error) {
	f.fs.events = append(f.fs.events, f.name+": "+err.Error())
}

func (f *copyErrorFile) Close() error {
	f.fs.events = append(f.fs.events, f.name+": close")
	if f.fs.closeErr != nil {
		return f.fs.closeErr
	}
	return f.File.Close()
}

type copyErrorFS struct {
	FileSystem
	readErr  error
	writeErr error
	closeErr error
	events   []string
}

func (fs *copyErrorFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (File, error) {
	f, err := fs.FileSystem.OpenFile(ctx, name, flag, perm)
	if err != nil {
		return nil, err
	}
	return &copyErrorFile{File: f, fs: fs, name: name}, nil
}

func TestCopyTransferError(t *testing.T) {
	ctx := context.Background()
	fs := &copyErrorFS{FileSystem: NewMemFS()}
	f, err := fs.FileSystem.OpenFile(ctx, "/src", os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("data")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}

	if status, err := copyFiles(ctx, fs, "/src", "/dst", true, infiniteDepth, 0); err != nil || status != http.StatusCreated {
		t.Fatalf("complete copy: status %d, err %v", status, err)
	}
	if want := []string{"/dst: close", "/src: close"}; !reflect.DeepEqual(fs.events, want) {
		t.Fatalf("complete copy: got events %v, want %v", fs.events, want)
	}

	readErr := errors.New("read error")
	writeErr := errors.New("write error")
	closeErr := errors.New("close error")
	for _, tt := range []struct {
		readErr, writeErr, closeErr, want error
	}{
		{readErr: readErr, closeErr: closeErr, want: readErr},
		{writeErr: writeErr, want: writeErr},
		{closeErr: closeErr, want: closeErr},
	} {
		fs.events = nil
		fs.readErr = tt.readErr
		fs.writeErr = tt.writeErr
		fs.closeErr = tt.closeErr
		status, err := copyFiles(ctx, fs, "/src", "/dst", true, infiniteDepth, 0)
		if !errors.Is(err, tt.want) || status != http.StatusInternalServerError {
			t.Fatalf("%v: status %d, err %v", tt.want, status, err)
		}
		// the source is informed after closing the destination
		want := []string{"/dst: close", "/src: copy interrupted: " + tt.want.Error(), "/src: close"}
		if tt.want != closeErr {
			want = append([]string{"/dst: " + tt.want.Error()}, want...)
		}
		if !reflect.DeepEqual(fs.events, want) {
			t.Fatalf("%v: got events %v, want %v", tt.want, fs.events, want)
		}
	}
}

func TestGetTransferError(t *testing.T) {
	ctx := context.Background()
	fs := &transferErrorFS{FileSystem: NewMemFS()}
	f, err := fs.FileSystem.OpenFile(ctx, "/a", os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write(make([]byte, 256*1024)); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	h := &Handler{
		FileSystem: fs,
		LockSystem: NewMemLS(),
	}

	h.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/a", nil))
	if len(fs.errs) != 0 {
		t.Fatalf("complete GET: got transfer errors %v", fs.errs)
	}
	w := &failingWriter{ResponseRecorder: httptest.NewRecorder(), remaining: 64 * 1024}
	h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/a", nil))
	if len(fs.errs) != 1 || fs.errs[0].Error() != "client connection lost" {
		t.Fatalf("interrupted GET: got transfer errors %v, want the write error", fs.errs)
	}
}

var (
	errBusy = errors.New("too many transfers")
	errFull = errors.New("storage full")
)

type fullFile struct {
	File
}

func (f *fullFile) Write([]byte) (int, error) {
	return 0, fmt.Errorf("write: %w", errFull)
}

type errorStatusFS struct {
	FileSystem
}

func (fs *errorStatusFS) OpenFile(ctx context.Context, name string, flag int, perm os.FileMode) (File, error) {
	switch name {
	case "/busy":
		return nil, fmt.Errorf("open: %w", errBusy)
	case "/full":
		f, err := fs.FileSystem.OpenFile(ctx, name, flag, perm)
		if err != nil {
			return nil, err
		}
		return &fullFile{File: f}, nil
	}
	return fs.FileSystem.OpenFile(ctx, name, flag, perm)
}

func TestErrorStatus(t *testing.T) {
	ctx := context.Background()
	fs := &errorStatusFS{FileSystem: NewMemFS()}
	f, err := fs.OpenFile(ctx, "/a", os.O_RDWR|os.O_CREATE, 0666)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.Write([]byte("content")); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	var calls int
	var loggedStatus int
	h := &Handler{
		FileSystem: fs,
		LockSystem: NewMemLS(),
		Logger: func(_ *http.Request, status int, _ error) {
			loggedStatus = status
		},
	}
	errorStatus := func(err error) int {
		calls++
		switch {
		case errors.Is(err, errBusy):
			return http.StatusTooManyRequests
		case errors.Is(err, errFull):
			return StatusInsufficientStorage
		}
		return 0
	}
	serve := func(method, name string) int {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, name, strings.NewReader("body")))
		if w.Code >= http.StatusBadRequest && loggedStatus != w.Code {
			t.Errorf("%s %s: logged status %d, sent %d", method, name, loggedStatus, w.Code)
		}
		return w.Code
	}

	testCases := []struct {
		method string
		name   string
		want   int
	}{
		{http.MethodGet, "/busy", http.StatusNotFound},
		{http.MethodPut, "/busy", http.StatusNotFound},
		{http.MethodPut, "/full", http.StatusMethodNotAllowed},
	}
	for _, tc := range testCases {
		if got := serve(tc.method, tc.name); got != tc.want {
			t.Errorf("without ErrorStatus, %s %s: got %d, want %d", tc.method, tc.name, got, tc.want)
		}
	}

	h.ErrorStatus = errorStatus
	testCases = []struct {
		method string
		name   string
		want   int
	}{
		{http.MethodGet, "/busy", http.StatusTooManyRequests},
		{http.MethodHead, "/busy", http.StatusTooManyRequests},
		{http.MethodPut, "/busy", http.StatusTooManyRequests},
		{http.MethodPut, "/full", StatusInsufficientStorage},
		{http.MethodGet, "/missing", http.StatusNotFound},
	}
	for _, tc := range testCases {
		if got := serve(tc.method, tc.name); got != tc.want {
			t.Errorf("%s %s: got %d, want %d", tc.method, tc.name, got, tc.want)
		}
	}
	if calls != len(testCases) {
		t.Errorf("ErrorStatus called %d times, want %d", calls, len(testCases))
	}

	calls = 0
	if got := serve(http.MethodGet, "/a"); got != http.StatusOK {
		t.Errorf("GET /a: got %d, want %d", got, http.StatusOK)
	}
	if got := serve(http.MethodPut, "/b"); got != http.StatusCreated {
		t.Errorf("PUT /b: got %d, want %d", got, http.StatusCreated)
	}
	if calls != 0 {
		t.Errorf("ErrorStatus called %d times for successful requests", calls)
	}
}
