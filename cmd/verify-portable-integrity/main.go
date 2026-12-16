// Command verify-portable-integrity checks member integrity in a portable ZIP.
package main

import (
	"context"
	"fmt"
	"os"
	"os/signal"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "Usage: verify-portable-integrity archive.zip")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := verify(ctx, os.Args[1])
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fmt.Println("Portable archive member integrity verified.")
}

func verify(ctx context.Context, path string) error {
	file, err := os.Open(path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("archive must be a regular file")
	}
	return portabledata.VerifyIntegrity(ctx, file, info.Size())
}
