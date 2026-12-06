package config

import (
	"os"
	"path/filepath"
	"testing"

	_ "github.com/docker/distribution/registry/storage/driver/s3-aws"
)

// registryctl loads the registry's own storage configuration; a copy threshold
// the patched registry accepts must not stop registryctl from starting.
func TestAppmanaRegistryctlLoadsACopyThresholdAboveFiveGiB(t *testing.T) {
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
    multipartcopythresholdsize: 9223372036854775807
http:
  addr: :5000
`), 0o600); err != nil {
		t.Fatal(err)
	}
	controllerConfig := filepath.Join(dir, "config.yml")
	if err := os.WriteFile(controllerConfig, []byte("protocol: http\nport: 8080\nregistry_config: "+registryConfig+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &Configuration{}
	if err := cfg.Load(controllerConfig, false); err != nil {
		t.Fatalf("registryctl refused the registry configuration: %v", err)
	}
	if cfg.StorageDriver.Name() != "s3aws" {
		t.Fatalf("storage driver %q, want s3aws", cfg.StorageDriver.Name())
	}
}
