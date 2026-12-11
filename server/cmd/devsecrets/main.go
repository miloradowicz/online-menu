// Command devsecrets writes the throwaway secrets the development Compose setup (compose.yaml at the
// repository root) needs, into dev/ next to it:
//
//	dev/secrets/                         the server's secrets folder (OTM_SECRETS_DIR)
//	  root.server-ca.tv-listener.crt/.key a test TV listener chain, valid for a year
//	  server.json                         the GUI's origin and the fake OpenID provider; limits at
//	                                      their defaults
//	dev/db_password                       a random database password, mounted into server and db
//	dev/entra_client_secret               a random client secret, mounted into server and fakeidp
//	dev/token_key                         a random refresh-token key, mounted into server
//
// Run it once from anywhere in the repository: go -C server run ./cmd/devsecrets. It refuses to
// overwrite: delete dev/ (and the database volume, which keeps the old password) to start again.
//
// For development only. The real chain comes from the offline CA tool (cmd/ca), and nothing written
// here may ever reach staging or production.
package main

import (
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"time"

	"github.com/miloradowicz/online-tv-menu/server/internal/config"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki"
	"github.com/miloradowicz/online-tv-menu/server/internal/pki/pkitest"
)

// composeFile marks the repository root, where dev/ is written.
const composeFile = "compose.yaml"

// serverJSON is the development server's configuration: no Caddy, so the GUI's origin is the admin
// listener; the issuer, client ID and callback are cmd/fakeidp's defaults, which compose.yaml runs.
const serverJSON = `{
  "guiOrigin": "http://localhost:8080",
  "oidc": {
    "issuer": "http://localhost:8081",
    "clientId": "online-tv-menu-dev"
  }
}
`

func main() {
	dir, err := write()
	if err != nil {
		fmt.Fprintln(os.Stderr, "devsecrets:", err)
		os.Exit(1)
	}
	fmt.Println("Wrote", dir)
	if runtime.GOOS == "linux" {
		// Docker Desktop doesn't keep file owners in bind mounts; Docker Engine on Linux does, and the
		// server's image runs as another user than the files' owner.
		fmt.Printf("On Linux, let the server's container run as you: put OTM_DEV_UID=%d into .env next to %s.\n", os.Getuid(), composeFile)
	}
	fmt.Println("Then: docker compose up --build")
}

// write writes dev/ and returns its path.
func write() (string, error) {
	root, err := repositoryRoot()
	if err != nil {
		return "", err
	}
	dev := filepath.Join(root, "dev")
	if _, err := os.Stat(dev); err == nil {
		return "", fmt.Errorf("%s exists already; delete it (and the database volume: docker compose down -v) to start again", dev)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return "", err
	}
	secrets := filepath.Join(dev, "secrets")
	if err := os.MkdirAll(secrets, 0o700); err != nil {
		return "", err
	}

	c := pkitest.NewChain(fatal{}, pkitest.Options{Validity: 365 * 24 * time.Hour, ListenerNames: []string{"server"}})
	pkitest.Write(fatal{}, secrets, pki.ListenerCertFile, pki.ListenerKeyFile, c.Listener.Key, c.Listener, c.Intermediate, c.Root)
	key := make([]byte, config.TokenKeySize)
	rand.Read(key)
	for _, f := range []struct{ path, content string }{
		{filepath.Join(secrets, config.FileName), serverJSON},
		{filepath.Join(dev, "db_password"), rand.Text() + "\n"},
		{filepath.Join(dev, "entra_client_secret"), rand.Text() + "\n"},
		{filepath.Join(dev, "token_key"), base64.StdEncoding.EncodeToString(key) + "\n"},
	} {
		if err := os.WriteFile(f.path, []byte(f.content), 0o600); err != nil {
			return "", err
		}
	}
	return dev, nil
}

// repositoryRoot finds the folder holding compose.yaml, from the working folder upwards.
func repositoryRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, composeFile)); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", fmt.Errorf("no %s in the working folder or above it: run this inside the repository", composeFile)
		}
		dir = parent
	}
}

// fatal stands in for a test in pkitest: a failure stops the command, leaving dev/ half written
// (delete it and run again).
type fatal struct{}

func (fatal) Helper() {}

func (fatal) Fatal(args ...any) {
	fmt.Fprintln(os.Stderr, "devsecrets:", fmt.Sprint(args...))
	os.Exit(1)
}
