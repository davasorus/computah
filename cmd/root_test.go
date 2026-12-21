package cmd

import (
	"testing"

	"github.com/spf13/viper"
)

func TestBaseOptionsPropagatesDashToken(t *testing.T) {
	old := viper.GetString("dash-token")
	viper.Set("dash-token", "test-dashboard-token")
	t.Cleanup(func() { viper.Set("dash-token", old) })

	opts := baseOptions()
	if opts.DashToken != "test-dashboard-token" {
		t.Fatalf("DashToken = %q, want configured token", opts.DashToken)
	}
	if opts.SetDashToken == nil {
		t.Fatal("SetDashToken must be wired")
	}
}
