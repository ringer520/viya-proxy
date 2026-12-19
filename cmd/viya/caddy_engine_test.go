package main

import (
	"archive/tar"
	"compress/gzip"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func buildTestTarGz(t *testing.T, files map[string]string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "archive.tar.gz")
	f, err := os.Create(path)
	if err != nil {
		t.Fatal(err)
	}
	gz := gzip.NewWriter(f)
	tw := tar.NewWriter(gz)
	for name, content := range files {
		hdr := &tar.Header{
			Name:     name,
			Mode:     0755,
			Size:     int64(len(content)),
			Typeflag: tar.TypeReg,
		}
		if err := tw.WriteHeader(hdr); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestRequiredCaddyEngineTagMatchesFile(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "build", "caddy", "ENGINE_VERSION"))
	if err != nil {
		t.Fatalf("read build/caddy/ENGINE_VERSION: %v", err)
	}
	want := strings.TrimSpace(string(raw))
	if want == "" {
		t.Fatal("build/caddy/ENGINE_VERSION must not be empty")
	}
	if requiredCaddyEngineTag != want {
		t.Fatalf("requiredCaddyEngineTag = %q, want %q from build/caddy/ENGINE_VERSION", requiredCaddyEngineTag, want)
	}
}

func TestShouldDownloadCaddyEngine(t *testing.T) {
	dir := t.TempDir()
	caddyPath := filepath.Join(dir, "caddy")

	// Missing binary -> must download.
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("missing Caddy binary must trigger download")
	}

	// Create binary without marker (legacy <= v0.8.0 install).
	if err := os.WriteFile(caddyPath, []byte("caddy"), 0755); err != nil {
		t.Fatal(err)
	}
	if shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("routine update with same engine tag must reuse existing unmarked Caddy")
	}
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.12.0-r1", "caddy-v2.11.7-r1") {
		t.Fatal("engine tag bump must download Caddy even on legacy unmarked install")
	}

	// Write marker file and verify exact match vs mismatch.
	if err := writeCaddyEngineTag(caddyPath, "caddy-v2.11.7-r1"); err != nil {
		t.Fatal(err)
	}
	if got := installedCaddyEngineTag(caddyPath); got != "caddy-v2.11.7-r1" {
		t.Fatalf("installedCaddyEngineTag = %q, want caddy-v2.11.7-r1", got)
	}
	if shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r1", "caddy-v2.11.7-r1") {
		t.Fatal("matching marker must skip download")
	}
	if !shouldDownloadCaddyEngine(caddyPath, "caddy-v2.11.7-r2", "caddy-v2.11.7-r1") {
		t.Fatal("mismatched marker must trigger download")
	}
}

func TestExtractArchiveBinariesDecoupledAndLegacy(t *testing.T) {
	// New decoupled archive: only viya-linux-amd64 + CADDY_ENGINE_TAG (no caddy binary).
	decoupled := buildTestTarGz(t, map[string]string{
		"viya-linux-amd64/bin/viya-linux-amd64": "viya-bin",
		"viya-linux-amd64/CADDY_ENGINE_TAG":     "caddy-v2.11.7-r1\n",
	})
	viyaStage, caddyStage, engineTag, err := extractArchiveBinaries(decoupled, t.TempDir())
	if err != nil {
		t.Fatalf("decoupled extract failed: %v", err)
	}
	if viyaStage == "" || caddyStage != "" || engineTag != "caddy-v2.11.7-r1" {
		t.Fatalf("decoupled extract = (%q, %q, %q)", viyaStage, caddyStage, engineTag)
	}

	// Legacy bundled archive: both viya and caddy binaries present.
	legacy := buildTestTarGz(t, map[string]string{
		"viya-linux-amd64/bin/viya-linux-amd64":  "viya-bin",
		"viya-linux-amd64/bin/caddy-linux-amd64": "caddy-bin",
	})
	viyaStage, caddyStage, engineTag, err = extractArchiveBinaries(legacy, t.TempDir())
	if err != nil {
		t.Fatalf("legacy extract failed: %v", err)
	}
	if viyaStage == "" || caddyStage == "" || engineTag != "" {
		t.Fatalf("legacy extract = (%q, %q, %q)", viyaStage, caddyStage, engineTag)
	}
}

func TestExtractCaddyArchiveBinary(t *testing.T) {
	archive := buildTestTarGz(t, map[string]string{
		"caddy-linux-amd64": "trimmed-caddy-binary",
		"ENGINE_VERSION":    "caddy-v2.11.7-r1\n",
	})
	staged, err := extractCaddyArchiveBinary(archive, t.TempDir())
	if err != nil {
		t.Fatalf("extractCaddyArchiveBinary: %v", err)
	}
	raw, err := os.ReadFile(staged)
	if err != nil || string(raw) != "trimmed-caddy-binary" {
		t.Fatalf("staged caddy = %q, %v", raw, err)
	}
}
