package client

import (
	"testing"

	"github.com/venatiodecorus/hurdbox/internal/api"
)

func TestValidateRejectsDifferentDaemonBuild(t *testing.T) {
	c := New(t.TempDir(), t.TempDir(), "new-build")
	err := c.validate(api.Status{APIVersion: api.Version, Version: "old-build", ConfigDir: c.ConfigDir})
	if err == nil {
		t.Fatal("expected daemon build mismatch")
	}
	if err := c.validate(api.Status{APIVersion: api.Version, Version: "new-build", ConfigDir: c.ConfigDir}); err != nil {
		t.Fatal(err)
	}
}
