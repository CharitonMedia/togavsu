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
	coreRecords := flag.Bool("core-records", false, "validate the manifest header and core JSONL record streams")
	flag.Parse()
	if *archive == "" || len(flag.Args()) != 0 {
		log.Fatal("usage: verify-portable-integrity -archive archive.zip")
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	err := verify(ctx, *archive, *manifestHeader, *coreRecords)
	stop()
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("Portable archive member integrity verified.")
}

func verify(ctx context.Context, path string, manifestHeader, coreRecords bool) error {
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
	if !manifestHeader && !coreRecords {
		return portabledata.VerifyIntegrity(ctx, file, info.Size())
	}
	verifyHeader := portabledata.VerifyManifestHeader
	if coreRecords {
		verifyHeader = portabledata.VerifyCoreRecordStreams
	}
	header, err := verifyHeader(ctx, file, info.Size())
	if err != nil {
		return err
	}
	fmt.Printf("Manifest header verified. Declared completeness: %s.\n", header.Completeness)
	if coreRecords {
		fmt.Println("Core record stream structure and ID uniqueness checked.")
	}
	return nil
}
