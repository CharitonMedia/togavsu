package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"

	"github.com/CharitonMedia/togavsu/internal/core"
	"github.com/CharitonMedia/togavsu/internal/modules"
)

type deployed map[string]string

func (d deployed) BaseURL(id string) string { return d[id] }
func (d deployed) Deploy(context.Context, modules.Deployment) error {
	return fmt.Errorf("unexpected redeploy during core-only upgrade")
}
func (d deployed) Stop(context.Context, string) error {
	return fmt.Errorf("unexpected module stop during core-only upgrade")
}
func (d deployed) Remove(context.Context, string) error {
	return fmt.Errorf("unexpected module removal during core-only upgrade")
}

func main() {
	var addresses deployed
	if err := json.Unmarshal([]byte(os.Getenv("SMS_MODULE_URLS")), &addresses); err != nil {
		log.Fatal(err)
	}
	key := sha256.Sum256([]byte("togavsu coretest synthetic key"))
	app, err := core.Open(context.Background(), core.Config{DatabaseURL: os.Getenv("SMS_UPGRADE_DSN"), Key: key[:], Domain: "firm.example", ModuleRuntime: addresses, DataDir: os.Getenv("SMS_DATA_DIR"), NoBackground: true})
	if err != nil {
		log.Fatal(err)
	}
	defer app.Close()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		log.Fatal(err)
	}
	if err := os.WriteFile(os.Getenv("SMS_READY"), []byte("http://"+listener.Addr().String()), 0600); err != nil {
		log.Fatal(err)
	}
	log.Fatal(http.Serve(listener, app.Handler()))
}
