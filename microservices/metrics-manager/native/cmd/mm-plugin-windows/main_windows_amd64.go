package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/sink"
	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
)

var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	profiles := flag.Bool("profiles", false, "watch Windows Telegraf inputs in telegraf.d beside the executable")
	destination := flag.String("out", "stdout", sink.Usage)
	flag.Parse()
	if *showVersion {
		fmt.Println("mm-plugin-windows", version)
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
	if *profiles {
		if err := runProfiles(os.Stdin, os.Stdout, filepath.Join(app, "telegraf.d"), filepath.Join(app, "telegraf-1.40.3", "telegraf.exe")); err != nil {
			log.Fatal(err)
		}
		return
	}
	if err := run(os.Stdin, *destination, filepath.Join(app, "metrics-options.conf")); err != nil {
		log.Fatal(err)
	}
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
		collector.Options = options.read()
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
