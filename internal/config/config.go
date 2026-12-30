// Package config loads Air-Mixer's settings from defaults, an optional YAML
// file, AIRMIXER_* environment variables and command-line overrides, in
// increasing precedence.
package config

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/spf13/viper"
)

// Config holds the application configuration.
type Config struct {
	Server   ServerConfig   `mapstructure:"server"`
	Database DatabaseConfig `mapstructure:"database"`
	Logging  LoggingConfig  `mapstructure:"logging"`
	Matinee  MatineeConfig  `mapstructure:"matinee"`
	// Setup declares servers, clients and routes to create or update on
	// startup, for deployments configured from a file, such as a
	// Kubernetes ConfigMap.
	Setup SetupConfig `mapstructure:"setup"`
}

// SetupConfig declares servers, clients and routes. Items are matched by
// id, or by an id made from the name when id is left out.
type SetupConfig struct {
	Servers []SetupServer `mapstructure:"servers"`
	Clients []SetupClient `mapstructure:"clients"`
	Routes  []SetupRoute  `mapstructure:"routes"`
}

// SetupServer declares an input. Enabled defaults to true.
type SetupServer struct {
	ID       string         `mapstructure:"id"`
	Name     string         `mapstructure:"name"`
	Protocol string         `mapstructure:"protocol"`
	Enabled  *bool          `mapstructure:"enabled"`
	Config   map[string]any `mapstructure:"config"`
}

// SetupClient declares an output. Enabled defaults to true.
type SetupClient struct {
	ID       string         `mapstructure:"id"`
	Name     string         `mapstructure:"name"`
	Protocol string         `mapstructure:"protocol"`
	Address  string         `mapstructure:"address"`
	Enabled  *bool          `mapstructure:"enabled"`
	Config   map[string]any `mapstructure:"config"`
}

// SetupRoute declares a route from a server to clients, by name. Enabled
// defaults to true and Volume to 1.
type SetupRoute struct {
	ID           string   `mapstructure:"id"`
	Name         string   `mapstructure:"name"`
	Source       string   `mapstructure:"source"`
	Destinations []string `mapstructure:"destinations"`
	MixMode      string   `mapstructure:"mix_mode"`
	Volume       *float64 `mapstructure:"volume"`
	Enabled      *bool    `mapstructure:"enabled"`
	Priority     int      `mapstructure:"priority"`
}

// ServerConfig holds network and storage settings.
type ServerConfig struct {
	// Host is the address the web UI and API listen on.
	Host string `mapstructure:"host"`
	// WebPort is the web UI and API port.
	WebPort int `mapstructure:"web_port"`
	// AirPlayPort is the first RTSP port for AirPlay receivers.
	AirPlayPort int `mapstructure:"airplay_port"`
	// AirPlayPortRange is the ports AirPlay receivers without an address
	// of their own take, in order, as "first-last". Empty means
	// airplay_port and the next DefaultAirPlayPorts-1 ports.
	AirPlayPortRange string `mapstructure:"airplay_port_range"`
	// DataDir holds the database and other state.
	DataDir string `mapstructure:"data_dir"`
	// Interface is the network interface AirPlay receivers advertise on,
	// or "auto".
	Interface string `mapstructure:"interface"`
	// PublicURL is how other machines reach the web port, such as
	// http://192.168.1.10:9001, for players that pull a stream from
	// Air-Mixer (Matinee outputs). Empty means this machine's address on
	// the way to them.
	PublicURL string `mapstructure:"public_url"`
	// Password, when set, is required to use the web UI and the API, and
	// cannot be changed in the web UI. Empty leaves the choice to the web
	// UI's Settings, where a password can be set and removed.
	Password string `mapstructure:"password"`
	// AutoAlign holds quicker speakers back so that they play in step
	// with slower ones on the same source, for the speaker types whose
	// latency is known (AirPlay, local, PulseAudio). On by default; turn
	// it off to line speakers up with their delays alone.
	AutoAlign bool `mapstructure:"auto_align"`
	// FollowDevices plays local and PulseAudio outputs a few tenths of a
	// percent faster or slower when needed, to stay in step with the
	// sound card's own clock instead of slowly drifting away from the
	// other speakers. On by default.
	FollowDevices bool `mapstructure:"follow_devices"`
}

// MatineeConfig holds the Matinee integration's settings.
type MatineeConfig struct {
	// URL is the Matinee server to use until one is set in the web UI,
	// such as http://192.168.1.20:7171.
	URL string `mapstructure:"url"`
}

// DatabaseConfig holds database settings.
type DatabaseConfig struct {
	// Path to the SQLite file. Empty means airmixer.db in DataDir.
	Path string `mapstructure:"path"`
}

// LoggingConfig holds logging settings.
type LoggingConfig struct {
	Level  string `mapstructure:"level"`  // debug, info, warn, error
	Format string `mapstructure:"format"` // text, json
}

// Addr returns the host:port the HTTP server listens on.
func (c *Config) Addr() string {
	return fmt.Sprintf("%s:%d", c.Server.Host, c.Server.WebPort)
}

// Load reads the configuration. If file is empty, config.yaml is looked up
// in the working directory, $HOME/.airmixer and /etc/airmixer, and a missing
// file is not an error.
func Load(file string) (*Config, error) {
	return LoadWithDataDir(file, nil)
}

// LoadWithDataDir is like Load but a non-nil directory overrides
// server.data_dir before the default database path is resolved.
func LoadWithDataDir(file string, dataDir *string) (*Config, error) {
	v := viper.New()
	setDefaults(v)

	v.SetEnvPrefix("AIRMIXER")
	v.SetEnvKeyReplacer(strings.NewReplacer(".", "_"))
	v.AutomaticEnv()

	if file != "" {
		v.SetConfigFile(file)
	} else {
		v.SetConfigName("config")
		v.SetConfigType("yaml")
		v.AddConfigPath(".")
		v.AddConfigPath("$HOME/.airmixer")
		v.AddConfigPath("/etc/airmixer")
	}
	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		if file != "" || !errors.As(err, &notFound) {
			return nil, fmt.Errorf("read config: %w", err)
		}
	}

	if dataDir != nil {
		v.Set("server.data_dir", *dataDir)
	}
	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("parse config: %w", err)
	}
	if cfg.Database.Path == "" {
		cfg.Database.Path = filepath.Join(cfg.Server.DataDir, "airmixer.db")
	}
	if err := cfg.Validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func setDefaults(v *viper.Viper) {
	v.SetDefault("server.host", "0.0.0.0")
	v.SetDefault("server.web_port", 9001)
	v.SetDefault("server.airplay_port", 49152)
	v.SetDefault("server.airplay_port_range", "")
	v.SetDefault("server.data_dir", "./data")
	v.SetDefault("server.interface", "auto")
	v.SetDefault("server.public_url", "")
	v.SetDefault("server.password", "")
	v.SetDefault("server.auto_align", true)
	v.SetDefault("server.follow_devices", true)
	v.SetDefault("matinee.url", "")
	v.SetDefault("database.path", "")
	v.SetDefault("logging.level", "info")
	v.SetDefault("logging.format", "text")
}

// Validate reports the first invalid setting.
func (c *Config) Validate() error {
	validPort := func(p int) bool { return p > 0 && p < 65536 }
	switch {
	case !validPort(c.Server.WebPort):
		return fmt.Errorf("config: invalid server.web_port %d", c.Server.WebPort)
	case !validPort(c.Server.AirPlayPort):
		return fmt.Errorf("config: invalid server.airplay_port %d", c.Server.AirPlayPort)
	case c.Server.AirPlayPortRange != "" && !validRange(c.Server.AirPlayPortRange):
		return fmt.Errorf("config: invalid server.airplay_port_range %q, want first-last such as 49152-49199", c.Server.AirPlayPortRange)
	case c.Server.DataDir == "":
		return errors.New("config: server.data_dir is required")
	}
	if p := c.Server.Password; p != "" && len(p) < 8 {
		return errors.New("config: server.password must be at least 8 characters")
	}
	if u := c.Server.PublicURL; u != "" && !strings.HasPrefix(u, "http://") && !strings.HasPrefix(u, "https://") {
		return fmt.Errorf("config: server.public_url %q must start with http:// or https://", u)
	}
	switch strings.ToLower(c.Logging.Level) {
	case "debug", "info", "warn", "warning", "error":
	default:
		return fmt.Errorf("config: invalid logging.level %q", c.Logging.Level)
	}
	switch strings.ToLower(c.Logging.Format) {
	case "text", "json":
	default:
		return fmt.Errorf("config: invalid logging.format %q", c.Logging.Format)
	}
	return nil
}

// DefaultAirPlayPorts is how many ports AirPlay receivers get when
// airplay_port_range is not set: 49152-49199 by default, which stops short
// of the Helm chart's room agents at 49200.
const DefaultAirPlayPorts = 48

// AirPlayPorts returns the first and last port of the AirPlay range.
func (s ServerConfig) AirPlayPorts() (first, last int) {
	if f, l, ok := parseRange(s.AirPlayPortRange); ok {
		return f, l
	}
	return s.AirPlayPort, min(s.AirPlayPort+DefaultAirPlayPorts-1, 65535)
}

func parseRange(r string) (first, last int, ok bool) {
	a, b, found := strings.Cut(strings.TrimSpace(r), "-")
	if !found {
		return 0, 0, false
	}
	first, err1 := strconv.Atoi(strings.TrimSpace(a))
	last, err2 := strconv.Atoi(strings.TrimSpace(b))
	if err1 != nil || err2 != nil || first < 1 || last > 65535 || first > last {
		return 0, 0, false
	}
	return first, last, true
}

func validRange(r string) bool {
	_, _, ok := parseRange(r)
	return ok
}
