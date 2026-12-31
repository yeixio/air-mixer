package service

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/yeixio/air-mixer/internal/db"
	"github.com/yeixio/air-mixer/internal/router"
)

// ConfigVersion is the format version of exported configuration documents.
const ConfigVersion = 1

// Config is a portable snapshot of the stored servers, clients and routes.
// It deliberately leaves out timestamps, sleep timers and pairing keys.
type Config struct {
	Version int            `json:"version"`
	Servers []ConfigServer `json:"servers"`
	Clients []ConfigClient `json:"clients"`
	Routes  []ConfigRoute  `json:"routes"`
}

// ConfigServer is one stored input in a configuration document.
type ConfigServer struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Protocol string `json:"protocol"`
	Enabled  bool   `json:"enabled"`
	Config   string `json:"config"`
}

// ConfigClient is one stored output in a configuration document. Pairing
// keys are secrets and are never exported.
type ConfigClient struct {
	ID       string  `json:"id"`
	Name     string  `json:"name"`
	Protocol string  `json:"protocol"`
	Address  string  `json:"address"`
	Enabled  bool    `json:"enabled"`
	Config   string  `json:"config"`
	Volume   float64 `json:"volume"`
}

// ConfigRoute is one stored route in a configuration document.
type ConfigRoute struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	SourceName string   `json:"source_name"`
	DestNames  []string `json:"dest_names"`
	MixMode    string   `json:"mix_mode"`
	Volume     float32  `json:"volume"`
	Enabled    bool     `json:"enabled"`
	Priority   int      `json:"priority"`
}

// ImportResult reports how many records an import contained.
type ImportResult struct {
	Servers int `json:"servers"`
	Clients int `json:"clients"`
	Routes  int `json:"routes"`
}

// ExportConfig returns every stored server, client and route as a portable
// document, sorted by ID so repeated exports are identical.
func (s *Service) ExportConfig(ctx context.Context) (*Config, error) {
	servers, err := s.db.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	clients, err := s.db.ListClients(ctx)
	if err != nil {
		return nil, err
	}
	routes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}
	cfg := &Config{
		Version: ConfigVersion,
		Servers: make([]ConfigServer, 0, len(servers)),
		Clients: make([]ConfigClient, 0, len(clients)),
		Routes:  make([]ConfigRoute, 0, len(routes)),
	}
	for _, v := range servers {
		cfg.Servers = append(cfg.Servers, ConfigServer{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Enabled: v.Enabled, Config: v.Config,
		})
	}
	for _, v := range clients {
		cfg.Clients = append(cfg.Clients, ConfigClient{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Address: v.Address,
			Enabled: v.Enabled, Config: v.Config, Volume: v.Volume,
		})
	}
	for _, v := range routes {
		dests := slices.Clone(v.DestNames)
		if dests == nil {
			dests = []string{}
		}
		cfg.Routes = append(cfg.Routes, ConfigRoute{
			ID: v.ID, Name: v.Name, SourceName: v.SourceName, DestNames: dests,
			MixMode: v.MixMode, Volume: float32(v.Volume), Enabled: v.Enabled, Priority: v.Priority,
		})
	}
	slices.SortFunc(cfg.Servers, func(a, b ConfigServer) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(cfg.Clients, func(a, b ConfigClient) int { return cmp.Compare(a.ID, b.ID) })
	slices.SortFunc(cfg.Routes, func(a, b ConfigRoute) int { return cmp.Compare(a.ID, b.ID) })
	return cfg, nil
}

// ImportConfig validates and applies a configuration document. Records are
// upserted by ID; with replace, records missing from the document are
// deleted. Nothing is changed when any record is invalid.
func (s *Service) ImportConfig(ctx context.Context, cfg *Config, replace bool) (*ImportResult, error) {
	if err := cfg.validate(s.factory); err != nil {
		return nil, err
	}

	s.routesMu.Lock()
	defer s.routesMu.Unlock()

	oldServers, err := s.db.ListServers(ctx)
	if err != nil {
		return nil, err
	}
	oldClients, err := s.db.ListClients(ctx)
	if err != nil {
		return nil, err
	}
	oldRoutes, err := s.db.ListRoutes(ctx)
	if err != nil {
		return nil, err
	}

	oldServerMap := indexServers(oldServers)
	oldClientMap := indexClients(oldClients)
	if !replace {
		for _, v := range cfg.Servers {
			if _, ok := oldClientMap[v.ID]; ok {
				return nil, invalid("config: server %q uses the id of an existing client; use replace=true or change the id", v.ID)
			}
		}
		for _, v := range cfg.Clients {
			if _, ok := oldServerMap[v.ID]; ok {
				return nil, invalid("config: client %q uses the id of an existing server; use replace=true or change the id", v.ID)
			}
		}
	}

	newServers, newClients, newRoutes := cfg.records()
	oldRouteMap := indexRoutes(oldRoutes)
	newServerMap := indexServers(newServers)
	newClientMap := indexClients(newClients)
	newRouteMap := indexRoutes(newRoutes)

	var write db.ConfigWrite
	for _, v := range newServers {
		if old, ok := oldServerMap[v.ID]; !ok || !sameServer(old, v) {
			write.Servers = append(write.Servers, v)
		}
	}
	for _, v := range newClients {
		if old, ok := oldClientMap[v.ID]; !ok || !sameClient(old, v) {
			write.Clients = append(write.Clients, v)
		}
	}
	for _, v := range newRoutes {
		if old, ok := oldRouteMap[v.ID]; !ok || !sameRoute(old, v) {
			write.Routes = append(write.Routes, v)
		}
	}
	if replace {
		for _, v := range oldRoutes {
			if _, ok := newRouteMap[v.ID]; !ok {
				write.DeleteRoutes = append(write.DeleteRoutes, v.ID)
			}
		}
		for _, v := range oldClients {
			if _, ok := newClientMap[v.ID]; !ok {
				write.DeleteClients = append(write.DeleteClients, v.ID)
			}
		}
		for _, v := range oldServers {
			if _, ok := newServerMap[v.ID]; !ok {
				write.DeleteServers = append(write.DeleteServers, v.ID)
			}
		}
	}
	slices.Sort(write.DeleteRoutes)
	slices.Sort(write.DeleteClients)
	slices.Sort(write.DeleteServers)

	if err := s.db.WriteConfig(ctx, write); err != nil {
		return nil, err
	}
	if err := s.applyImportedConfig(ctx, oldServers, oldClients, oldRoutes, newServers, newClients, newRoutes, replace); err != nil {
		// Starting an adapter can still fail (for example when a port is
		// taken). Put the previous database and running system back.
		s.log.Warn("imported configuration could not be applied, rolling back", "err", err)
		if rerr := s.db.RestoreConfig(ctx, oldServers, oldClients, oldRoutes); rerr != nil {
			s.log.Error("roll back imported configuration in database", "err", rerr)
			return nil, fmt.Errorf("apply imported configuration: %v; roll back database: %w", err, rerr)
		}
		rerr := s.rebuildRuntime(ctx, oldServers, oldClients, oldRoutes)
		s.loadSleep(oldClients)
		if rerr != nil {
			s.log.Error("roll back imported configuration in runtime", "err", rerr)
			return nil, fmt.Errorf("apply imported configuration: %v; roll back runtime: %w", err, rerr)
		}
		return nil, fmt.Errorf("apply imported configuration: %w", err)
	}
	return &ImportResult{Servers: len(newServers), Clients: len(newClients), Routes: len(newRoutes)}, nil
}

// validate checks every record and cross-reference without touching the
// database or the running system.
func (c *Config) validate(f Factory) error {
	if c == nil {
		return invalid("config document is required")
	}
	if c.Version != ConfigVersion {
		return invalid("config: unsupported version %d (want %d)", c.Version, ConfigVersion)
	}
	if c.Servers == nil {
		return invalid("config: servers must be an array")
	}
	if c.Clients == nil {
		return invalid("config: clients must be an array")
	}
	if c.Routes == nil {
		return invalid("config: routes must be an array")
	}

	serverIDs := make(map[string]bool, len(c.Servers))
	for i, v := range c.Servers {
		if v.ID == "" {
			return invalid("config: servers[%d]: id is required", i)
		}
		if serverIDs[v.ID] {
			return invalid("config: duplicate server id %q", v.ID)
		}
		serverIDs[v.ID] = true
		if err := validateCommon(v.ID, v.Name, v.Protocol); err != nil {
			return configRecordError("server", i, v.ID, err)
		}
		if _, err := f.Server(&db.Server{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Enabled: v.Enabled, Config: v.Config,
		}); err != nil {
			return configRecordError("server", i, v.ID, err)
		}
	}

	clientIDs := make(map[string]bool, len(c.Clients))
	for i, v := range c.Clients {
		if v.ID == "" {
			return invalid("config: clients[%d]: id is required", i)
		}
		if clientIDs[v.ID] {
			return invalid("config: duplicate client id %q", v.ID)
		}
		if serverIDs[v.ID] {
			return invalid("config: id %q is used by both a server and a client", v.ID)
		}
		clientIDs[v.ID] = true
		if err := validateCommon(v.ID, v.Name, v.Protocol); err != nil {
			return configRecordError("client", i, v.ID, err)
		}
		if v.Volume < 0 || v.Volume > 1 {
			return configRecordError("client", i, v.ID, invalidCode("route_volume_range", map[string]any{"volume": v.Volume}))
		}
		if _, err := f.Client(&db.Client{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Address: v.Address,
			Enabled: v.Enabled, Config: v.Config, Volume: v.Volume,
		}); err != nil {
			return configRecordError("client", i, v.ID, err)
		}
	}

	routeIDs := make(map[string]bool, len(c.Routes))
	for i, v := range c.Routes {
		if v.ID == "" {
			return invalid("config: routes[%d]: id is required", i)
		}
		if routeIDs[v.ID] {
			return invalid("config: duplicate route id %q", v.ID)
		}
		routeIDs[v.ID] = true
		if err := checkRoute(router.Route{
			ID: v.ID, Name: v.Name, SourceName: v.SourceName, DestNames: v.DestNames,
			MixMode: router.MixMode(v.MixMode), Volume: v.Volume,
			Enabled: v.Enabled, Priority: v.Priority,
		}); err != nil {
			return configRecordError("route", i, v.ID, err)
		}
	}
	return nil
}

func configRecordError(kind string, index int, id string, err error) error {
	where := fmt.Sprintf("config: %s[%d]", kind, index)
	if id != "" {
		where += fmt.Sprintf(" (%s)", id)
	}
	var ie *InvalidError
	if errors.As(err, &ie) {
		return &InvalidError{Reason: where + ": " + ie.Reason, Code: ie.Code, Params: ie.Params}
	}
	return invalid("%s: %v", where, err)
}

// records converts a document into database records. Routes with no mix
// mode get the same default as a single route created through the API.
func (c *Config) records() ([]*db.Server, []*db.Client, []*db.Route) {
	servers := make([]*db.Server, 0, len(c.Servers))
	for _, v := range c.Servers {
		servers = append(servers, &db.Server{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Enabled: v.Enabled, Config: v.Config,
		})
	}
	clients := make([]*db.Client, 0, len(c.Clients))
	for _, v := range c.Clients {
		clients = append(clients, &db.Client{
			ID: v.ID, Name: v.Name, Protocol: v.Protocol, Address: v.Address,
			Enabled: v.Enabled, Config: v.Config, Volume: v.Volume,
		})
	}
	routes := make([]*db.Route, 0, len(c.Routes))
	for _, v := range c.Routes {
		mixMode := v.MixMode
		if mixMode == "" {
			mixMode = string(router.MixModeReplace)
		}
		routes = append(routes, &db.Route{
			ID: v.ID, Name: v.Name, SourceName: v.SourceName, DestNames: slices.Clone(v.DestNames),
			MixMode: mixMode, Volume: float64(v.Volume), Enabled: v.Enabled, Priority: v.Priority,
		})
	}
	return servers, clients, routes
}

func indexServers(list []*db.Server) map[string]*db.Server {
	out := make(map[string]*db.Server, len(list))
	for _, v := range list {
		out[v.ID] = v
	}
	return out
}

func indexClients(list []*db.Client) map[string]*db.Client {
	out := make(map[string]*db.Client, len(list))
	for _, v := range list {
		out[v.ID] = v
	}
	return out
}

func indexRoutes(list []*db.Route) map[string]*db.Route {
	out := make(map[string]*db.Route, len(list))
	for _, v := range list {
		out[v.ID] = v
	}
	return out
}

func sameServer(a, b *db.Server) bool {
	return a.Name == b.Name && a.Protocol == b.Protocol && a.Enabled == b.Enabled && a.Config == b.Config
}

func sameClient(a, b *db.Client) bool {
	return sameClientRuntime(a, b) && a.Volume == b.Volume
}

// sameClientRuntime compares the fields that require reconnecting an
// adapter. A volume change can be applied to the running client instead.
func sameClientRuntime(a, b *db.Client) bool {
	return a.Name == b.Name && a.Protocol == b.Protocol && a.Address == b.Address &&
		a.Enabled == b.Enabled && a.Config == b.Config
}

func sameRoute(a, b *db.Route) bool {
	return a.Name == b.Name && a.SourceName == b.SourceName && slices.Equal(a.DestNames, b.DestNames) &&
		a.MixMode == b.MixMode && a.Volume == b.Volume && a.Enabled == b.Enabled && a.Priority == b.Priority
}

// applyImportedConfig brings the running adapters and router in step with
// a configuration that is already stored, changing only what differs.
func (s *Service) applyImportedConfig(
	ctx context.Context,
	oldServers []*db.Server, oldClients []*db.Client, oldRoutes []*db.Route,
	newServers []*db.Server, newClients []*db.Client, newRoutes []*db.Route,
	replace bool,
) error {
	oldServerMap := indexServers(oldServers)
	oldClientMap := indexClients(oldClients)
	oldRouteMap := indexRoutes(oldRoutes)
	newServerMap := indexServers(newServers)
	newClientMap := indexClients(newClients)
	newRouteMap := indexRoutes(newRoutes)

	// Stop audio that belonged to removed routes and devices first. Without
	// replace, records absent from the document are left alone.
	if replace {
		for _, v := range oldRoutes {
			if _, ok := newRouteMap[v.ID]; !ok {
				if err := s.router.RemoveRoute(v.ID); err != nil && !errors.Is(err, router.ErrNotFound) {
					return fmt.Errorf("remove route %q: %w", v.ID, err)
				}
			}
		}
		for _, v := range oldClients {
			if _, ok := newClientMap[v.ID]; !ok {
				s.stopClient(v.ID)
				s.scheduleSleep(v.ID, nil)
				s.CancelPairing(v.ID)
				s.router.SetSinkVolume(v.ID, 1)
				s.router.SetSinkDelay(v.ID, 0)
				s.router.SetSinkLatency(v.ID, 0, false)
			}
		}
		for _, v := range oldServers {
			if _, ok := newServerMap[v.ID]; !ok {
				s.stopServer(v.ID)
			}
		}
	}

	// Stop adapters that are disabled or about to be restarted.
	for _, v := range newClients {
		old, ok := oldClientMap[v.ID]
		if !v.Enabled || (ok && !sameClientRuntime(old, v)) {
			s.stopClient(v.ID)
		}
	}
	for _, v := range newServers {
		old, ok := oldServerMap[v.ID]
		if !v.Enabled || (ok && !sameServer(old, v)) {
			s.stopServer(v.ID)
		}
	}

	// Update or add routes while the affected adapters are stopped.
	for _, v := range newRoutes {
		old, ok := oldRouteMap[v.ID]
		route := toRouter(v)
		switch {
		case !ok:
			if err := s.router.AddRoute(route); err != nil {
				return fmt.Errorf("add route %q: %w", v.ID, err)
			}
		case !sameRoute(old, v):
			if err := s.router.UpdateRoute(route); err != nil {
				if !errors.Is(err, router.ErrNotFound) {
					return fmt.Errorf("update route %q: %w", v.ID, err)
				}
				if err := s.router.AddRoute(route); err != nil {
					return fmt.Errorf("add route %q: %w", v.ID, err)
				}
			}
		default:
			if _, err := s.router.Route(v.ID); errors.Is(err, router.ErrNotFound) {
				if err := s.router.AddRoute(route); err != nil {
					return fmt.Errorf("add route %q: %w", v.ID, err)
				}
			} else if err != nil {
				return fmt.Errorf("route %q: %w", v.ID, err)
			}
		}
	}

	// Start new or changed adapters, then apply speaker volume and delay.
	for _, v := range newClients {
		if !v.Enabled {
			continue
		}
		old, ok := oldClientMap[v.ID]
		if !ok || !sameClientRuntime(old, v) {
			if err := s.startClient(v); err != nil {
				return fmt.Errorf("start client %q: %w", v.ID, err)
			}
		}
	}
	for _, v := range newServers {
		if !v.Enabled {
			continue
		}
		old, ok := oldServerMap[v.ID]
		if !ok || !sameServer(old, v) {
			if err := s.startServer(ctx, v); err != nil {
				return fmt.Errorf("start server %q: %w", v.ID, err)
			}
		}
	}
	for _, v := range newClients {
		s.applyVolume(v.ID, v.Volume)
		s.router.SetSinkDelay(v.ID, routerDelay(v))
	}
	return nil
}

// rebuildRuntime stops every stored adapter and route and starts them again
// from the given records. It is the safe way to restore the running system
// after a failed import, when the partial state is unknown.
func (s *Service) rebuildRuntime(ctx context.Context, servers []*db.Server, clients []*db.Client, routes []*db.Route) error {
	keepClient := make(map[string]bool, len(clients))
	for _, v := range clients {
		keepClient[v.ID] = true
	}
	for _, st := range s.manager.Status() {
		if st.Kind == "client" {
			s.stopClient(st.ID)
			if !keepClient[st.ID] {
				s.router.SetSinkVolume(st.ID, 1)
				s.router.SetSinkDelay(st.ID, 0)
				s.router.SetSinkLatency(st.ID, 0, false)
			}
		} else {
			s.stopServer(st.ID)
		}
	}
	for _, st := range s.router.Routes() {
		if st.Transient {
			continue
		}
		if err := s.router.RemoveRoute(st.ID); err != nil && !errors.Is(err, router.ErrNotFound) {
			return err
		}
	}
	for _, v := range clients {
		s.router.SetSinkVolume(v.ID, float32(v.Volume))
		s.router.SetSinkDelay(v.ID, routerDelay(v))
	}
	for _, v := range servers {
		if v.Enabled {
			if err := s.startServer(ctx, v); err != nil {
				return fmt.Errorf("start server %q: %w", v.ID, err)
			}
		}
	}
	for _, v := range clients {
		if v.Enabled {
			if err := s.startClient(v); err != nil {
				return fmt.Errorf("start client %q: %w", v.ID, err)
			}
		}
	}
	for _, v := range routes {
		if err := s.router.AddRoute(toRouter(v)); err != nil {
			return fmt.Errorf("add route %q: %w", v.ID, err)
		}
	}
	for _, v := range clients {
		s.applyVolume(v.ID, v.Volume)
	}
	return nil
}
