package config

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestConfigWatcherReattachesAfterRepeatedAtomicReplace(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(configPath, []byte("[general]\nlayout = \"dwindle\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	watcher, err := NewConfigWatcher()
	if err != nil {
		t.Fatal(err)
	}
	defer watcher.Stop()

	reloaded := make(chan string, 8)
	watcher.Start(configPath, func(cfg *TOMLConfig) {
		if cfg.General != nil {
			reloaded <- cfg.General.Layout
		}
	})

	for i, layout := range []string{"master", "monocle"} {
		writeAtomicConfig(t, configPath, layout, i)
		waitForLayout(t, reloaded, layout)
	}

	// After multiple inode replacements, an in-place edit must still be
	// observed by the watch attached to the latest config file.
	if err := os.WriteFile(configPath, []byte("[general]\nlayout = \"scrolling\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	waitForLayout(t, reloaded, "scrolling")
}

func writeAtomicConfig(t *testing.T, path, layout string, seq int) {
	t.Helper()
	tmpPath := filepath.Join(filepath.Dir(path), fmt.Sprintf("config-%d.tmp", seq))
	if err := os.WriteFile(tmpPath, []byte(fmt.Sprintf("[general]\nlayout = %q\n", layout)), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		t.Fatal(err)
	}
}

func waitForLayout(t *testing.T, reloaded <-chan string, want string) {
	t.Helper()
	timer := time.NewTimer(3 * time.Second)
	defer timer.Stop()

	for {
		select {
		case got := <-reloaded:
			if got == want {
				return
			}
		case <-timer.C:
			t.Fatalf("timed out waiting for config layout %q", want)
		}
	}
}
