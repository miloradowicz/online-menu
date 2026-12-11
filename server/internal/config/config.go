// Package config loads the server's configuration (SPEC §3.7, §14.2) from three sources:
//
//   - the environment, set by Docker Compose and the deploy: the version the server reports, the
//     path of the secrets folder, the listeners' addresses, the database's address, and the paths of
//     the secret files;
//   - one JSON file in the secrets folder, server.json: the deployment's own settings, none of them
//     secret (the GUI's origin, the OpenID issuer and client ID, the limits);
//   - one file per secret (agreed 2026-12-09): the database password, the Entra client credential
//     and the refresh-token key, each mounted by Compose and
//     named in the environment by its path. No secret is in the environment itself, which anyone who
//     can inspect the container can read, and one file can be mounted into every container that
//     needs it.
//
// Every setting has exactly one source.
//
// The file is read strictly: an unknown or repeated name (names are case-sensitive), a value of the
// wrong type, anything after the object and a limit below 1 stop the start. A typo then fails loudly
// instead of silently leaving a default in place.
package config

import (
	"bytes"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// The environment variables.
const (
	// EnvVersion holds the version the server reports, set by the deploy (SPEC §14.6): a release's
	// version, or a commit ID on staging.
	EnvVersion = "OTM_VERSION"
	// EnvSecretsDir holds the absolute path of the secrets folder (SPEC §3.6).
	EnvSecretsDir = "OTM_SECRETS_DIR"
	// EnvAdminAddr holds the admin listener's address (SPEC §3.5); default DefaultAdminAddr.
	EnvAdminAddr = "OTM_ADMIN_ADDR"
	// EnvTVAddr holds the TV listener's address (SPEC §3.5); default DefaultTVAddr.
	EnvTVAddr = "OTM_TV_ADDR"
	// EnvDatabaseURL holds the database's address, user and name, without the password, e.g.
	// "postgres://otm@db:5432/otm".
	EnvDatabaseURL = "OTM_DATABASE_URL"
	// EnvDatabasePasswordFile holds the absolute path of the file holding the database password.
	EnvDatabasePasswordFile = "OTM_DATABASE_PASSWORD_FILE"
	// EnvEntraClientSecretFile holds the absolute path of the file holding the Entra client
	// credential (SPEC §3.7).
	EnvEntraClientSecretFile = "OTM_ENTRA_CLIENT_SECRET_FILE"
	// EnvTokenKeyFile holds the absolute path of the file holding the key that encrypts refresh
	// tokens: 32 random bytes in standard base64 (SPEC §4.3).
	EnvTokenKeyFile = "OTM_TOKEN_KEY_FILE"
)

// TokenKeySize is the refresh-token key's size in bytes: an AES-256 key.
const TokenKeySize = 32

// The listeners' default addresses: every interface of the container.
const (
	DefaultAdminAddr = ":8080"
	DefaultTVAddr    = ":8443"
)

// FileName is the name of the configuration file in the secrets folder.
const FileName = "server.json"

// Config is the server's checked configuration, with every default applied.
type Config struct {
	Version          string
	SecretsDir       string
	AdminAddr        string
	TVAddr           string
	DatabaseURL      string // without the password
	DatabasePassword Secret
	Limits           Limits

	// GUIOrigin is the GUI's origin, e.g. https://menu.example.com; the sign-in's redirect address is
	// below it (SPEC §3.7).
	GUIOrigin string
	OIDC      OIDC
	// EntraClientSecret is the client credential, from its own file.
	EntraClientSecret Secret
	// TokenKey is the refresh-token key, base64 as in its file; its decoded size is checked.
	TokenKey Secret
}

// OIDC is the sign-in's OpenID provider: Entra, or the fake provider in development (SPEC §3.7).
type OIDC struct {
	// Issuer is the issuer address, e.g. https://login.microsoftonline.com/<tenant ID>/v2.0, which
	// pins the tenant.
	Issuer string
	// ClientID is the application (client) ID.
	ClientID string
}

// Limits are the limits per network address (SPEC §9.2). They are raised when the stores reach the
// server through one shared address.
type Limits struct {
	RegistrationRequestsPerMinute int
	OpenPendingStreams            int
	TimeRequestsPerMinute         int
}

// Secret is a secret setting. It prints and logs as "[secret]", so a configuration printed or logged
// by mistake doesn't leak it; Reveal gives the value.
type Secret string

// Reveal returns the secret's value.
func (s Secret) Reveal() string { return string(s) }

// String hides the value from fmt.
func (Secret) String() string { return "[secret]" }

// GoString hides the value from fmt's %#v.
func (Secret) GoString() string { return "[secret]" }

// LogValue hides the value from slog.
func (Secret) LogValue() slog.Value { return slog.StringValue("[secret]") }

// MarshalText hides the value from encoding/json and anything else that encodes text, e.g. slog's
// JSON handler logging a whole Config.
func (Secret) MarshalText() ([]byte, error) { return []byte("[secret]"), nil }

// defaultLimits apply wherever the file sets no limit (SPEC §9.2).
var defaultLimits = Limits{RegistrationRequestsPerMinute: 20, OpenPendingStreams: 20, TimeRequestsPerMinute: 60}

// file is the configuration file's shape. A nil pointer is a setting left out (or null), which keeps
// its default.
type file struct {
	GUIOrigin *string `json:"guiOrigin"`
	OIDC      struct {
		Issuer   *string `json:"issuer"`
		ClientID *string `json:"clientId"`
	} `json:"oidc"`
	LimitsPerAddress struct {
		RegistrationRequestsPerMinute *int `json:"registrationRequestsPerMinute"`
		OpenPendingStreams            *int `json:"openPendingStreams"`
		TimeRequestsPerMinute         *int `json:"timeRequestsPerMinute"`
	} `json:"limitsPerAddress"`
}

// Load reads and checks the configuration; getenv is os.Getenv outside tests. It reports every
// problem it finds, not only the first.
func Load(getenv func(string) string) (Config, error) {
	cfg := Config{
		Version:     strings.TrimSpace(getenv(EnvVersion)),
		SecretsDir:  getenv(EnvSecretsDir),
		DatabaseURL: getenv(EnvDatabaseURL),
	}
	var errs []error
	if cfg.Version == "" {
		errs = append(errs, fmt.Errorf("%s is not set", EnvVersion))
	}
	for _, a := range []struct {
		env, fallback string
		to            *string
	}{
		{EnvAdminAddr, DefaultAdminAddr, &cfg.AdminAddr},
		{EnvTVAddr, DefaultTVAddr, &cfg.TVAddr},
	} {
		*a.to = getenv(a.env)
		if *a.to == "" {
			*a.to = a.fallback
		}
		if err := checkAddr(*a.to); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", a.env, err))
		}
	}
	if cfg.AdminAddr == cfg.TVAddr && !strings.HasSuffix(cfg.AdminAddr, ":0") { // port 0: two free ports
		errs = append(errs, fmt.Errorf("%s and %s must differ, both are %q", EnvAdminAddr, EnvTVAddr, cfg.AdminAddr))
	}
	if err := checkDatabaseURL(cfg.DatabaseURL); err != nil {
		errs = append(errs, fmt.Errorf("%s: %w", EnvDatabaseURL, err))
	}
	for _, s := range []struct {
		env string
		to  *Secret
	}{
		{EnvDatabasePasswordFile, &cfg.DatabasePassword},
		{EnvEntraClientSecretFile, &cfg.EntraClientSecret},
		{EnvTokenKeyFile, &cfg.TokenKey},
	} {
		if v, err := readSecret(getenv, s.env); err != nil {
			errs = append(errs, err)
		} else {
			*s.to = v
		}
	}
	if cfg.TokenKey != "" {
		if _, err := DecodeTokenKey(cfg.TokenKey); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", EnvTokenKeyFile, err))
		}
	}
	switch {
	case cfg.SecretsDir == "":
		errs = append(errs, fmt.Errorf("%s is not set", EnvSecretsDir))
	case !filepath.IsAbs(cfg.SecretsDir):
		errs = append(errs, fmt.Errorf("%s must be an absolute path, not %q", EnvSecretsDir, cfg.SecretsDir))
	default:
		if err := readFile(filepath.Join(cfg.SecretsDir, FileName), &cfg); err != nil {
			errs = append(errs, err)
		}
	}
	if err := errors.Join(errs...); err != nil {
		return Config{}, err
	}
	return cfg, nil
}

// checkAddr checks a listener address: an optional host and a port number, e.g. ":8080" or
// "127.0.0.1:8080". Port 0 (any free port) is allowed, for tests.
func checkAddr(addr string) error {
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return fmt.Errorf("%q is not a listener address like \":8080\"", addr)
	}
	if n, err := strconv.Atoi(port); err != nil || n < 0 || n > 65535 {
		return fmt.Errorf("%q has no valid port number", addr)
	}
	return nil
}

// checkDatabaseURL checks the database's URL. It must not hold a password: that belongs in the file.
// Its errors never quote the URL, which might hold one.
func checkDatabaseURL(raw string) error {
	if raw == "" {
		return errors.New("is not set")
	}
	u, err := url.Parse(raw)
	if err != nil {
		return errors.New("is not a URL like postgres://user@host:5432/name")
	}
	if _, has := u.User.Password(); has {
		return fmt.Errorf("must not hold the password: it goes into the file named by %s", EnvDatabasePasswordFile)
	}
	if (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" || u.User.Username() == "" ||
		strings.Trim(u.Path, "/") == "" || u.Opaque != "" {
		return errors.New("must be a URL like postgres://user@host:5432/name, with a user, a host and a database name")
	}
	return nil
}

// checkOrigin checks the GUI's origin: a scheme and a host (with a port, if any), nothing more. It
// must be https, except on this machine (development without Caddy), where browsers accept the secure
// cookies over http too.
func checkOrigin(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.Path != "" || u.RawQuery != "" || u.Fragment != "" ||
		!secureScheme(u) {
		return errors.New("must be an origin like https://menu.example.com: https, a host, no path")
	}
	return nil
}

// checkIssuer checks the OpenID issuer address: https (or http on this machine, for the fake
// provider), a host, perhaps a path; no query. The address is compared with the provider's own
// exactly, so a slash at the end matters.
func checkIssuer(s string) error {
	u, err := url.Parse(s)
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || !secureScheme(u) {
		return errors.New("must be an address like https://login.microsoftonline.com/<tenant ID>/v2.0")
	}
	return nil
}

// secureScheme reports whether u is https, or http to this machine.
func secureScheme(u *url.URL) bool {
	switch u.Scheme {
	case "https":
		return true
	case "http":
		h := u.Hostname()
		return h == "localhost" || net.ParseIP(h).IsLoopback()
	}
	return false
}

// DecodeTokenKey decodes the refresh-token key from its file's text: standard base64 of
// TokenKeySize bytes. Its errors don't quote the text.
func DecodeTokenKey(s Secret) ([]byte, error) {
	key, err := base64.StdEncoding.DecodeString(s.Reveal())
	if err != nil || len(key) != TokenKeySize {
		return nil, fmt.Errorf("must hold %d random bytes in standard base64 (44 characters)", TokenKeySize)
	}
	return key, nil
}

// readSecret reads the secret file named by the environment variable env. The file holds the secret
// alone; one line break at its end (as editors add) is dropped, nothing else. Errors name the variable
// and the file, never the content.
func readSecret(getenv func(string) string, env string) (Secret, error) {
	path := getenv(env)
	switch {
	case path == "":
		return "", fmt.Errorf("%s is not set", env)
	case !filepath.IsAbs(path):
		return "", fmt.Errorf("%s must be an absolute path, not %q", env, path)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("%s: %w", env, err) // an *fs.PathError: the file, no content
	}
	s := strings.TrimSuffix(strings.TrimSuffix(string(data), "\n"), "\r")
	if s == "" {
		return "", fmt.Errorf("%s: %s is empty", env, path)
	}
	return Secret(s), nil
}

// readFile reads the configuration file at path into cfg. Its errors name the file and the setting
// and quote little from it (a number, or the one character a syntax error stopped at): it holds no
// secret today, but that keeps one put there by mistake out of the log.
func readFile(path string, cfg *Config) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err // an *fs.PathError, which names the file
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return fmt.Errorf("%s is empty: it must hold a JSON object, at least {}", path)
	}
	var f *file
	if err := json.Unmarshal(data, &f, json.RejectUnknownMembers(true)); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	if f == nil {
		return fmt.Errorf("%s must hold a JSON object, at least {}", path)
	}

	var errs []error
	for _, s := range []struct {
		name  string
		value *string
		to    *string
		check func(string) error
	}{
		{"guiOrigin", f.GUIOrigin, &cfg.GUIOrigin, checkOrigin},
		{"oidc.issuer", f.OIDC.Issuer, &cfg.OIDC.Issuer, checkIssuer},
		{"oidc.clientId", f.OIDC.ClientID, &cfg.OIDC.ClientID, func(string) error { return nil }},
	} {
		switch {
		case s.value == nil || *s.value == "":
			errs = append(errs, fmt.Errorf("%s: %s is not set", path, s.name))
		default:
			if err := s.check(*s.value); err != nil {
				errs = append(errs, fmt.Errorf("%s: %s %w", path, s.name, err))
			}
			*s.to = *s.value
		}
	}

	cfg.Limits = defaultLimits
	for _, s := range []struct {
		name  string
		value *int
		to    *int
	}{
		{"registrationRequestsPerMinute", f.LimitsPerAddress.RegistrationRequestsPerMinute, &cfg.Limits.RegistrationRequestsPerMinute},
		{"openPendingStreams", f.LimitsPerAddress.OpenPendingStreams, &cfg.Limits.OpenPendingStreams},
		{"timeRequestsPerMinute", f.LimitsPerAddress.TimeRequestsPerMinute, &cfg.Limits.TimeRequestsPerMinute},
	} {
		switch {
		case s.value == nil:
			// Left out: the default stays.
		case *s.value < 1:
			errs = append(errs, fmt.Errorf("%s: limitsPerAddress.%s must be at least 1, not %d", path, s.name, *s.value))
		default:
			*s.to = *s.value
		}
	}
	return errors.Join(errs...)
}
