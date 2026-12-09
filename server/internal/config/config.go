// Package config loads the server's configuration (SPEC §3.7, §14.2) from two sources:
//
//   - the environment, set by Docker Compose and the deploy: the version the server reports, the
//     path of the secrets folder and the listeners' addresses;
//   - one JSON file in the secrets folder, server.json: the deployment's own settings, secrets
//     included.
//
// Every setting has exactly one source. Nothing in the file can be overridden from the environment,
// so a secret never has to go into Compose's environment, which anyone who can inspect the container
// can read.
//
// The file is read strictly: an unknown or repeated name (names are case-sensitive), a value of the
// wrong type, anything after the object and a limit below 1 stop the start. A typo then fails loudly
// instead of silently leaving a default in place.
package config

import (
	"bytes"
	"encoding/json/v2"
	"errors"
	"fmt"
	"net"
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
)

// The listeners' default addresses: every interface of the container.
const (
	DefaultAdminAddr = ":8080"
	DefaultTVAddr    = ":8443"
)

// FileName is the name of the configuration file in the secrets folder.
const FileName = "server.json"

// Config is the server's checked configuration, with every default applied.
type Config struct {
	Version    string
	SecretsDir string
	AdminAddr  string
	TVAddr     string
	Limits     Limits
}

// Limits are the limits per network address (SPEC §9.2). They are raised when the stores reach the
// server through one shared address.
type Limits struct {
	RegistrationRequestsPerMinute int
	OpenPendingStreams            int
	TimeRequestsPerMinute         int
}

// defaultLimits apply wherever the file sets no limit (SPEC §9.2).
var defaultLimits = Limits{RegistrationRequestsPerMinute: 20, OpenPendingStreams: 20, TimeRequestsPerMinute: 60}

// file is the configuration file's shape. A nil pointer is a setting left out (or null), which keeps
// its default.
type file struct {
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
		Version:    strings.TrimSpace(getenv(EnvVersion)),
		SecretsDir: getenv(EnvSecretsDir),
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
	switch {
	case cfg.SecretsDir == "":
		errs = append(errs, fmt.Errorf("%s is not set", EnvSecretsDir))
	case !filepath.IsAbs(cfg.SecretsDir):
		errs = append(errs, fmt.Errorf("%s must be an absolute path, not %q", EnvSecretsDir, cfg.SecretsDir))
	default:
		limits, err := readFile(filepath.Join(cfg.SecretsDir, FileName))
		if err != nil {
			errs = append(errs, err)
		}
		cfg.Limits = limits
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

// readFile reads the configuration file at path. The file holds secrets, so its errors name the file
// and the setting but quote no text from it: at most a number (a limit, or a number where text
// belongs), or the one character a syntax error stopped at.
func readFile(path string) (Limits, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Limits{}, err // an *fs.PathError, which names the file
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return Limits{}, fmt.Errorf("%s is empty: it must hold a JSON object, at least {}", path)
	}
	var f *file
	if err := json.Unmarshal(data, &f, json.RejectUnknownMembers(true)); err != nil {
		return Limits{}, fmt.Errorf("%s: %w", path, err)
	}
	if f == nil {
		return Limits{}, fmt.Errorf("%s must hold a JSON object, at least {}", path)
	}

	limits := defaultLimits
	var errs []error
	for _, s := range []struct {
		name  string
		value *int
		to    *int
	}{
		{"registrationRequestsPerMinute", f.LimitsPerAddress.RegistrationRequestsPerMinute, &limits.RegistrationRequestsPerMinute},
		{"openPendingStreams", f.LimitsPerAddress.OpenPendingStreams, &limits.OpenPendingStreams},
		{"timeRequestsPerMinute", f.LimitsPerAddress.TimeRequestsPerMinute, &limits.TimeRequestsPerMinute},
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
	if err := errors.Join(errs...); err != nil {
		return Limits{}, err
	}
	return limits, nil
}
