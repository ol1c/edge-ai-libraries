package main

import (
	"bufio"
	"flag"
	"fmt"
	"io"
	"log"
	"os"

	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/sink"
	"github.com/open-edge-platform/edge-ai-libraries/microservices/metrics-manager/native/internal/winmetrics"
)

var version = "dev"

func main() {
	showVersion := flag.Bool("version", false, "print the version and exit")
	destination := flag.String("out", "stdout", sink.Usage)
	flag.Parse()
	if *showVersion {
		fmt.Println("mm-plugin-windows", version)
		return
	}
	log.SetPrefix("mm-plugin-windows: ")
	if err := run(os.Stdin, *destination); err != nil {
		log.Fatal(err)
	}
}

func run(input io.Reader, destination string) error {
	output, err := sink.Open(destination)
	if err != nil {
		return err
	}
	defer output.Close()
	collector := winmetrics.New()
	defer collector.Close()
	scanner := bufio.NewScanner(input)
	var buffer []byte
	for scanner.Scan() {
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
