package config

import (
	"os"
	"path/filepath"
	"testing"

	_ "github.com/docker/distribution/registry/storage/driver/s3-aws"
)

func loadRegistryctlWithUploadConcurrency(t *testing.T, concurrency string) error {
	t.Helper()
	dir := t.TempDir()
	registryConfig := filepath.Join(dir, "registry.yml")
	if err := os.WriteFile(registryConfig, []byte(`version: 0.1
storage:
  s3:
    accesskey: a
    secretkey: s
    region: us-east-1
    bucket: bucket
    regionendpoint: http://127.0.0.1:1
    multipartuploadmaxconcurrency: `+concurrency+`
http:
  addr: :5000
`), 0o600); err != nil {
		t.Fatal(err)
	}
	controllerConfig := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(controllerConfig, []byte("protocol: http\nport: 8080\nregistry_config: "+registryConfig+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return (&Configuration{}).Load(controllerConfig, false)
}

// registryctl builds its storage driver from the registry's configuration, so
// it reads the upload concurrency with the same driver code as the registry.
func TestAppmanaRegistryctlReadsUploadConcurrencyLikeTheRegistry(t *testing.T) {
	if err := loadRegistryctlWithUploadConcurrency(t, "4"); err != nil {
		t.Fatalf("registryctl refused multipartuploadmaxconcurrency 4: %v", err)
	}
	if err := loadRegistryctlWithUploadConcurrency(t, "0"); err == nil {
		t.Fatal("registryctl accepted multipartuploadmaxconcurrency 0, which the registry refuses")
	}
}
