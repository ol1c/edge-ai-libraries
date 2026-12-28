package main

import (
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/tui"
)

func TestLocalCommand(t *testing.T) {
	for _, test := range []struct {
		args           string
		local, invalid bool
	}{
		{"", true, false}, {"-once", true, false}, {"-start", true, false}, {"-stop", true, false},
		{"-reload", true, false}, {"-reload -once", false, true}, {"-start -reload", false, true},
		{"--uninstall", true, false}, {"-uninstall -keep-setup --what-if", true, false},
		{"--keep-setup", false, true}, {"--what-if", false, true}, {"--uninstall -once", false, true},
		{"-uninstall -start", false, true}, {"-uninstall -endpoint http://localhost", false, true},
		{"-endpoint http://localhost:9999/metrics", false, false}, {"-version", false, false},
		{"-start -stop", false, true}, {"-stop -once", false, true}, {"extra", false, true}, {"-interval 0", false, true},
	} {
		flags := flag.NewFlagSet("test", flag.ContinueOnError)
		options := tui.RegisterStartupFlags(flags)
		if err := flags.Parse(strings.Fields(test.args)); err != nil {
			t.Fatal(err)
		}
		local, err := localCommand(flags, options)
		if local != test.local || (err != nil) != test.invalid {
			t.Errorf("%q: local=%v error=%v", test.args, local, err)
		}
	}
}

func TestSeedSettings(t *testing.T) {
	root, legacy := t.TempDir(), t.TempDir()
	defaults := filepath.Join(root, "defaults")
	if err := os.Mkdir(defaults, 0700); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"metrics-options.conf", "tui-dashboard.json", "tui-charts.json"} {
		if err := os.WriteFile(filepath.Join(defaults, name), []byte("default"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(legacy, "metrics-options.conf"), []byte("custom"), 0600); err != nil {
		t.Fatal(err)
	}
	for _, old := range []string{legacy, ""} {
		if err := seedSettings(root, old); err != nil {
			t.Fatal(err)
		}
		if data, err := os.ReadFile(filepath.Join(root, "config", "metrics-options.conf")); err != nil || string(data) != "custom" {
			t.Fatalf("settings: %s, %v", data, err)
		}
	}
}
