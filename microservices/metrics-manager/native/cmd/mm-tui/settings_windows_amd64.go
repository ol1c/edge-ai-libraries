package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func (app installation) initializeSettings(active, plugin string, installing bool) error {
	if _, err := os.Stat(filepath.Join(active, "current")); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	legacy := ""
	if local := os.Getenv("LOCALAPPDATA"); local != "" {
		legacy = filepath.Join(local, "MM-prototype")
	}
	if err := seedSettings(app.root, legacy); err != nil {
		return err
	}
	if installing {
		if err := publishSettings(app.config, active, plugin); err == nil {
			return nil
		} else {
			fmt.Fprintf(os.Stderr, "Using defaults: %v\n", err)
		}
	}
	return publishSettings(filepath.Join(app.root, "defaults"), active, plugin)
}

func publishSettings(source, active, plugin string) error {
	if err := os.MkdirAll(active, 0700); err != nil {
		return err
	}
	stage, err := os.MkdirTemp(active, "settings-")
	if err != nil {
		return err
	}
	committed := false
	defer func() {
		if !committed {
			_ = os.RemoveAll(stage)
		}
	}()
	if err := copySetting(filepath.Join(source, "metrics-options.conf"), filepath.Join(stage, "metrics-options.conf")); err != nil {
		return err
	}
	profiles := filepath.Join(stage, "telegraf.d")
	if err := os.Mkdir(profiles, 0700); err != nil {
		return err
	}
	entries, err := os.ReadDir(filepath.Join(source, "telegraf.d"))
	if err != nil && !(errors.Is(err, os.ErrNotExist) && filepath.Base(source) == "defaults") {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".conf") {
			continue
		}
		info, err := entry.Info()
		if err != nil || !info.Mode().IsRegular() || info.Size() > 65536 {
			return fmt.Errorf("%s: expected a regular profile up to 64 KiB", entry.Name())
		}
		if err := copySetting(filepath.Join(source, "telegraf.d", entry.Name()), filepath.Join(profiles, entry.Name())); err != nil {
			return err
		}
	}
	if output, err := exec.Command(plugin, "-check", stage).CombinedOutput(); err != nil {
		return fmt.Errorf("settings not applied: %w: %s", err, strings.ReplaceAll(string(output), stage, source))
	}
	current := filepath.Join(active, "current")
	previous, _ := os.ReadFile(current)
	pointer := filepath.Join(stage, "current")
	if err := os.WriteFile(pointer, []byte(filepath.Base(stage)), 0600); err != nil {
		return err
	}
	if err := os.Rename(pointer, current); err != nil {
		return err
	}
	committed = true
	versions, _ := os.ReadDir(active)
	for _, version := range versions {
		if version.IsDir() && strings.HasPrefix(version.Name(), "settings-") && version.Name() != string(previous) && version.Name() != filepath.Base(stage) {
			_ = os.RemoveAll(filepath.Join(active, version.Name()))
		}
	}
	return nil
}

func seedSettings(root, legacy string) error {
	config := filepath.Join(root, "config")
	profiles := filepath.Join(config, "telegraf.d")
	_, statErr := os.Stat(profiles)
	if err := os.MkdirAll(profiles, 0700); err != nil {
		return err
	}
	if errors.Is(statErr, os.ErrNotExist) && legacy != "" {
		old := filepath.Join(legacy, "telegraf.d")
		entries, err := os.ReadDir(old)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		for _, entry := range entries {
			name := entry.Name()
			if entry.Type().IsRegular() && (strings.HasSuffix(name, ".conf") || strings.HasSuffix(name, ".conf.disabled")) {
				if err := copySetting(filepath.Join(old, name), filepath.Join(profiles, name)); err != nil {
					return err
				}
			}
		}
	}
	for _, name := range []string{"metrics-options.conf", "tui-dashboard.json", "tui-charts.json"} {
		source := filepath.Join(root, "defaults", name)
		if legacy != "" {
			old := filepath.Join(legacy, name)
			if info, err := os.Lstat(old); err == nil && info.Mode().IsRegular() {
				source = old
			}
		}
		if err := copySetting(source, filepath.Join(config, name)); err != nil {
			return err
		}
	}
	return nil
}

func copySetting(source, destination string) error {
	if _, err := os.Lstat(destination); !errors.Is(err, os.ErrNotExist) {
		return err
	}
	data, err := os.ReadFile(source)
	if err != nil {
		return err
	}
	file, err := os.OpenFile(destination, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	_, err = file.Write(data)
	return errors.Join(err, file.Close())
}
