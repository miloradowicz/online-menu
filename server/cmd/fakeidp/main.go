// Command fakeidp runs a fake OpenID provider in place of Microsoft Entra, for signing in to a
// development server without Entra (plan T2.1). It is never part of a deployment.
//
//	go run ./cmd/fakeidp -client-secret-file <file with the server's client secret>
//
// Sign-in shows a page to pick one of four accounts: an Admin, a menu manager, one with both roles
// and one with none. Its home page changes their roles, disables them, or simulates an outage; a
// change reaches a session at its next refresh.
package main

import (
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/miloradowicz/online-tv-menu/server/internal/fakeidp"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "fakeidp:", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	fs := flag.NewFlagSet("fakeidp", flag.ContinueOnError)
	addr := fs.String("addr", "localhost:8081", "address to listen on")
	issuer := fs.String("issuer", "http://localhost:8081", "issuer address, as the server is configured with it")
	clientID := fs.String("client-id", "online-tv-menu-dev", "the client ID the server uses")
	secretFile := fs.String("client-secret-file", "", "file holding the client secret the server uses (required)")
	redirect := fs.String("redirect-uri", "http://localhost:8080/api/sign-in/callback", "the registered redirect address")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *secretFile == "" {
		return errors.New("-client-secret-file is required")
	}
	secret, err := os.ReadFile(*secretFile)
	if err != nil {
		return err
	}
	p, err := fakeidp.New(fakeidp.Config{
		Issuer:       *issuer,
		ClientID:     *clientID,
		ClientSecret: strings.TrimRight(string(secret), "\r\n"),
		RedirectURIs: []string{*redirect},
	})
	if err != nil {
		return err
	}
	for _, u := range devUsers {
		p.AddUser(u)
	}

	slog.Info("fake identity provider", "issuer", *issuer, "listen", *addr, "redirect", *redirect)
	srv := &http.Server{Addr: *addr, Handler: p, ReadHeaderTimeout: 10 * time.Second}
	return srv.ListenAndServe()
}

// devUsers are the accounts to sign in with; fixed IDs, so history entries name the same users after a
// restart.
var devUsers = []fakeidp.User{
	{ID: "00000000-0000-4000-8000-00000000a001", Name: "Dev Admin", Roles: []string{fakeidp.RoleAdmin}},
	{ID: "00000000-0000-4000-8000-00000000a002", Name: "Dev Manager", Roles: []string{fakeidp.RoleMenuManager}},
	{ID: "00000000-0000-4000-8000-00000000a003", Name: "Dev Both", Roles: []string{fakeidp.RoleMenuManager, fakeidp.RoleAdmin}},
	{ID: "00000000-0000-4000-8000-00000000a004", Name: "Dev No Role"},
}
