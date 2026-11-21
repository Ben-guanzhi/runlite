package detect

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDetectProfiles(t *testing.T) {
	dir := t.TempDir()
	res := filepath.Join(dir, "src", "main", "resources")
	os.MkdirAll(res, 0o755)
	os.WriteFile(filepath.Join(res, "application.yml"), []byte("server:\n  port: 8080\n"), 0o644)
	os.WriteFile(filepath.Join(res, "application-dev.yml"), []byte(""), 0o644)
	os.WriteFile(filepath.Join(res, "application-prod.yml"), []byte(""), 0o644)
	os.WriteFile(filepath.Join(res, "application-test.properties"), []byte(""), 0o644)
	// Non-profile file should be ignored
	os.WriteFile(filepath.Join(res, "logback.xml"), []byte(""), 0o644)

	profiles := detectProfiles(dir)
	if len(profiles) != 3 {
		t.Fatalf("detectProfiles: got %v, want 3 profiles", profiles)
	}
	// dev should be first
	if profiles[0] != "dev" {
		t.Fatalf("dev should be first, got %v", profiles)
	}
}

func TestDetectDefaultProfile(t *testing.T) {
	dir := t.TempDir()
	res := filepath.Join(dir, "src", "main", "resources")
	os.MkdirAll(res, 0o755)
	// With comment handling
	os.WriteFile(filepath.Join(res, "application.yml"), []byte("spring:\n  profiles:\n    active: dev\n"), 0o644)
	got := detectDefaultProfile(dir)
	if got != "dev" {
		t.Fatalf("detectDefaultProfile: got %q want dev", got)
	}

	// With env var syntax
	os.WriteFile(filepath.Join(res, "application.yml"), []byte("spring:\n  profiles:\n    active: ${SPRING_PROFILES_ACTIVE:prod}\n"), 0o644)
	got = detectDefaultProfile(dir)
	if got != "prod" {
		t.Fatalf("detectDefaultProfile env syntax: got %q want prod", got)
	}
}

func TestDetectDefaultProfile_NoProfile(t *testing.T) {
	dir := t.TempDir()
	res := filepath.Join(dir, "src", "main", "resources")
	os.MkdirAll(res, 0o755)
	os.WriteFile(filepath.Join(res, "application.yml"), []byte("server:\n  port: 8080\n"), 0o644)
	got := detectDefaultProfile(dir)
	if got != "" {
		t.Fatalf("detectDefaultProfile with no profiles: got %q want empty", got)
	}
}
