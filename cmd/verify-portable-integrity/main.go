// Command verify-portable-integrity checks member integrity in a portable ZIP.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"

	"github.com/CharitonMedia/togavsu/internal/portabledata"
)

func main() {
	archive := flag.String("archive", "", "path to the portable ZIP")
	manifestHeader := flag.Bool("manifest-header", false, "also validate the manifest header")
	flag.Parse()
	if *archive == "" || len(flag.Args()) != 0 {
		log.Fatal("usage: verify-portable-integrity -archive archive.zip")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := verify(ctx, *archive, *manifestHeader)
	stop()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Portable archive member integrity verified.")
}

func verify(ctx context.Context, path string, manifestHeader bool) error {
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
	if !manifestHeader {
		return portabledata.VerifyIntegrity(ctx, file, info.Size())
	}
	header, err := portabledata.VerifyManifestHeader(ctx, file, info.Size())
	if err != nil {
		return err
	}
	fmt.Printf("Manifest header verified. Declared completeness: %s.\n", header.Completeness)
	return nil
}
