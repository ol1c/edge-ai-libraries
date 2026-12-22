package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/sink"
	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
)

var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	profiles := flag.Bool("profiles", false, "watch Windows Telegraf inputs in telegraf.d")
	check := flag.String("check", "", "validate the options and profiles in a configuration directory")
	destination := flag.String("out", "stdout", sink.Usage)
	flag.Parse()
	if *showVersion {
		fmt.Println("mm-plugin-windows", version)
		return
	}
	if *check != "" {
		if err := checkConfig(*check); err != nil {
			log.Fatal(err)
		}
		return
	}
	role := "metrics-manager-hardware"
	if *profiles {
		role = "metrics-manager-telegraf-profiles"
	}
	log.SetPrefix(role + ": ")
	fmt.Fprintf(os.Stderr, "I! %s: started (PID %d)\n", role, os.Getpid())
	self, err := os.Executable()
	if err != nil {
		log.Fatal(err)
	}
	app := filepath.Dir(self)
	telegraf := filepath.Join(app, "telegraf-1.40.3", "telegraf.exe")
	if config := os.Getenv("MM_WINDOWS_CONFIG"); config != "" {
		telegraf = filepath.Join(app, "telegraf.exe")
		app = config
	}
	if *profiles {
		if err := runProfiles(os.Stdin, os.Stdout, filepath.Join(app, "telegraf.d"), telegraf); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(os.Stdin, *destination, filepath.Join(app, "metrics-options.conf")); err != nil {
		log.Fatal(err)
	}
}

func checkConfig(dir string) error {
	path := filepath.Join(dir, "metrics-options.conf")
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	if _, err := parseOptions(data, winmetrics.Options{}); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	profiles := filepath.Join(dir, "telegraf.d")
	entries, err := os.ReadDir(profiles)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !strings.HasSuffix(entry.Name(), ".conf") || !entry.Type().IsRegular() {
			continue
		}
		path := filepath.Join(profiles, entry.Name())
		info, err := entry.Info()
		if err != nil || info.Size() > 65536 {
			return fmt.Errorf("%s: unreadable or larger than 64 KiB", path)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if _, err := profileConfig(strings.TrimSuffix(entry.Name(), ".conf"), data); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	}
	return nil
}

func activeSettings(dir string) string {
	if dir != os.Getenv("MM_WINDOWS_CONFIG") {
		return dir
	}
	data, err := os.ReadFile(filepath.Join(dir, "current"))
	name := string(data)
	if err != nil || !strings.HasPrefix(name, "settings-") || filepath.Base(name) != name {
		return ""
	}
	return filepath.Join(dir, name)
}

func run(input io.Reader, destination, path string) error {
	output, err := sink.Open(destination)
	if err != nil {
		return err
	}
	defer output.Close()
	collector := winmetrics.New()
	defer collector.Close()
	options := optionsFile{path: path}
	scanner := bufio.NewScanner(input)
	var buffer []byte
	for scanner.Scan() {
		if dir := activeSettings(filepath.Dir(path)); dir != "" {
			options.path = filepath.Join(dir, "metrics-options.conf")
			collector.Options = options.read()
		}
		buffer = buffer[:0]
		for _, point := range collector.Collect() {
			line, err := point.Append(buffer)
			if err != nil {
				log.Print(err)
				continue
			}
			buffer = line
		}
		if _, err := output.Write(buffer); err != nil {
			return err
		}
	}
	return scanner.Err()
}
