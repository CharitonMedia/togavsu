// Command verify-portable-documents checks original versions and renditions
// in a portable ZIP without writing the archive.
package main

import (
	"context"
	"log"
	"os"
	"os/signal"

	"github.com/CharitonMedia/togavsu/internal/portabledocuments"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := portabledocuments.Main(ctx, commandArgs(), os.Stdout)
	stop()
	if err != nil {
		log.Fatal(err)
	}
}

func commandArgs() []string {
	var args []string
	first := true
	for _, arg := range os.Args {
		if first {
			first = false
			continue
		}
		args = append(args, arg)
	}
	return args
}
