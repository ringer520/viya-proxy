package main

import (
	"bytes"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func checkSiteContent(t *testing.T, path, want string) {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil || string(data) != want {
		t.Fatalf("read %s = %q, %v, want %q", path, data, err, want)
	}
}

func TestCreateSiteFileExclusive(t *testing.T) {
	app, db, dir := newStaticFilesApp(t, "test.example")
	defer db.Close()
	home := filepath.Join(dir, "index.html")
	if err := os.WriteFile(home, []byte("HOME"), 0600); err != nil {
		t.Fatal(err)
	}
	makeRequest := func() *http.Request {
		req := uploadRequest(t, map[string]string{"index.html": ""})
		req.URL.RawQuery = "path=docs&create=1&overwrite=1"
		return req
	}
	results := make(chan int, 2)
	for range 2 {
		req := makeRequest()
		go func() {
			rec := httptest.NewRecorder()
			app.uploadSiteFiles(rec, req)
			results <- rec.Code
		}()
	}
	first, second := <-results, <-results
	if !(first == 201 && second == 409 || first == 409 && second == 201) {
		t.Fatalf("concurrent create: %d, %d", first, second)
	}
	checkSiteContent(t, home, "HOME")
	checkSiteContent(t, filepath.Join(dir, "docs", "index.html"), "")
	// The old drawer put the directory in the multipart form.
	var body bytes.Buffer
	writer := multipart.NewWriter(&body)
	if err := writer.WriteField("path", "legacy"); err != nil {
		t.Fatal(err)
	}
	if err := writer.WriteField("relative_paths", "index.html"); err != nil {
		t.Fatal(err)
	}
	if _, err := writer.CreateFormFile("files", "index.html"); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("POST", "/upload", &body)
	req.SetPathValue("id", "1")
	req.Header.Set("Content-Type", writer.FormDataContentType())
	rec := httptest.NewRecorder()
	app.uploadSiteFiles(rec, req)
	if rec.Code != 201 {
		t.Fatalf("legacy create: %d %s", rec.Code, rec.Body.String())
	}
	checkSiteContent(t, home, "HOME")
	checkSiteContent(t, filepath.Join(dir, "legacy", "index.html"), "")
}

func TestSiteUploadConflictPolicy(t *testing.T) {
	for _, kind := range []string{"folder", "zip"} {
		t.Run(kind, func(t *testing.T) {
			app, db, dir := newStaticFilesApp(t, "test.example")
			defer db.Close()
			target := filepath.Join(dir, "docs", "assets")
			if err := os.MkdirAll(target, 0750); err != nil {
				t.Fatal(err)
			}
			old := filepath.Join(target, "app.js")
			if err := os.WriteFile(old, []byte("old"), 0600); err != nil {
				t.Fatal(err)
			}
			files := map[string]string{"assets/app.js": "new", "assets/other.js": "second"}
			if kind == "zip" {
				files = map[string]string{"site.zip": buildZip(t, files).String()}
			}
			upload := func(query string, want int) *httptest.ResponseRecorder {
				req := uploadRequest(t, files)
				req.URL.RawQuery = "path=docs" + query
				rec := httptest.NewRecorder()
				app.uploadSiteFiles(rec, req)
				if rec.Code != want {
					t.Fatalf("%s: %d %s", query, rec.Code, rec.Body.String())
				}
				return rec
			}
			rec := upload("&overwrite=ask", 409)
			var response struct{ Conflicts []string }
			if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil || len(response.Conflicts) != 1 || response.Conflicts[0] != "assets/app.js" {
				t.Fatalf("conflicts: %s", rec.Body.String())
			}
			if _, err := os.Stat(filepath.Join(target, "other.js")); !os.IsNotExist(err) {
				t.Error("batch wrote before confirmation")
			}
			checkSiteContent(t, old, "old")
			rec = upload("&overwrite=0", 201)
			if !strings.Contains(rec.Body.String(), `"skipped":1`) {
				t.Error(rec.Body.String())
			}
			checkSiteContent(t, old, "old")
			checkSiteContent(t, filepath.Join(target, "other.js"), "second")
			upload("", 201)
			checkSiteContent(t, old, "old")
			upload("&overwrite=1", 201)
			checkSiteContent(t, old, "new")
		})
	}
}

func TestCorruptZipKeepsOriginal(t *testing.T) {
	app, db, dir := newStaticFilesApp(t, "test.example")
	defer db.Close()
	path := filepath.Join(dir, "index.html")
	if err := os.WriteFile(path, []byte("HOME"), 0600); err != nil {
		t.Fatal(err)
	}
	data := buildZip(t, map[string]string{"index.html": "replacement"}).Bytes()
	// Damage just the checksum in the central directory. The entry is
	// discoverable at preflight, then fails only after its data is read.
	idx := bytes.Index(data, []byte("PK\x01\x02"))
	if idx < 0 {
		t.Fatal("missing central directory")
	}
	data[idx+16] ^= 1
	req := uploadRequest(t, map[string]string{"site.zip": string(data)})
	req.URL.RawQuery = "overwrite=1"
	rec := httptest.NewRecorder()
	app.uploadSiteFiles(rec, req)
	if rec.Code != 400 {
		t.Fatalf("damaged archive: %d %s", rec.Code, rec.Body.String())
	}
	checkSiteContent(t, path, "HOME")
	if files, err := os.ReadDir(dir); err != nil || len(files) != 1 {
		t.Fatalf("temporary file left behind: %v %v", files, err)
	}
}

func TestSiteUploadRejectsDirectoryAndFileAncestorConflicts(t *testing.T) {
	app, db, dir := newStaticFilesApp(t, "test.example")
	defer db.Close()
	if err := os.MkdirAll(filepath.Join(dir, "existing-dir"), 0750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "blocker"), []byte("file"), 0600); err != nil {
		t.Fatal(err)
	}

	// Uploading a file whose path is an existing directory must fail before writing.
	req := uploadRequest(t, map[string]string{"existing-dir": "data", "innocent.txt": "ok"})
	req.URL.RawQuery = "overwrite=ask"
	rec := httptest.NewRecorder()
	app.uploadSiteFiles(rec, req)
	if rec.Code != 400 {
		t.Fatalf("file over directory: %d %s", rec.Code, rec.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "innocent.txt")); !os.IsNotExist(err) {
		t.Fatal("batch wrote files despite directory collision")
	}

	// Uploading under a path whose ancestor is a regular file must fail preflight.
	req2 := uploadRequest(t, map[string]string{"blocker/child.txt": "data", "innocent.txt": "ok"})
	req2.URL.RawQuery = "overwrite=ask"
	rec2 := httptest.NewRecorder()
	app.uploadSiteFiles(rec2, req2)
	if rec2.Code != 400 {
		t.Fatalf("file ancestor collision: %d %s", rec2.Code, rec2.Body.String())
	}
	if _, err := os.Stat(filepath.Join(dir, "innocent.txt")); !os.IsNotExist(err) {
		t.Fatal("batch wrote files despite ancestor file collision")
	}

	// Exclusive create over an existing directory still returns 409 conflict.
	req3 := uploadRequest(t, map[string]string{"existing-dir": ""})
	req3.URL.RawQuery = "create=1"
	rec3 := httptest.NewRecorder()
	app.uploadSiteFiles(rec3, req3)
	if rec3.Code != 409 {
		t.Fatalf("create over directory: %d %s", rec3.Code, rec3.Body.String())
	}
}
