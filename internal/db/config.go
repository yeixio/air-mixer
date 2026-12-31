package db

import "context"

// ConfigWrite describes the stored configuration changes of one import.
// Servers, clients and routes are upserted by ID; the delete lists are
// applied in the same transaction. Hidden client fields (pairing keys and
// sleep timers) and creation times are left untouched on update.
type ConfigWrite struct {
	Servers       []*Server
	Clients       []*Client
	Routes        []*Route
	DeleteServers []string
	DeleteClients []string
	DeleteRoutes  []string
}

// WriteConfig applies a ConfigWrite atomically. Either every change is
// stored, or none is.
func (db *DB) WriteConfig(ctx context.Context, w ConfigWrite) error {
	tx, err := db.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, id := range w.DeleteRoutes {
		if _, err := tx.ExecContext(ctx, `DELETE FROM routes WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, id := range w.DeleteClients {
		if _, err := tx.ExecContext(ctx, `DELETE FROM clients WHERE id = ?`, id); err != nil {
			return err
		}
	}
	for _, id := range w.DeleteServers {
		if _, err := tx.ExecContext(ctx, `DELETE FROM servers WHERE id = ?`, id); err != nil {
			return err
		}
	}

	ts := now()
	for _, v := range w.Servers {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO servers (id, name, protocol, enabled, config, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				name = excluded.name, protocol = excluded.protocol, enabled = excluded.enabled,
				config = excluded.config, updated_at = excluded.updated_at`,
			v.ID, v.Name, v.Protocol, v.Enabled, v.Config, ts, ts); err != nil {
			return err
		}
	}
	for _, v := range w.Clients {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO clients (id, name, protocol, address, enabled, config, volume, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				name = excluded.name, protocol = excluded.protocol, address = excluded.address,
				enabled = excluded.enabled, config = excluded.config, volume = excluded.volume,
				updated_at = excluded.updated_at`,
			v.ID, v.Name, v.Protocol, v.Address, v.Enabled, v.Config, v.Volume, ts, ts); err != nil {
			return err
		}
	}
	for _, v := range w.Routes {
		dests, err := encodeNames(v.DestNames)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO routes (id, name, source_name, dest_names, mix_mode, volume, enabled, priority, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			 ON CONFLICT(id) DO UPDATE SET
				name = excluded.name, source_name = excluded.source_name, dest_names = excluded.dest_names,
				mix_mode = excluded.mix_mode, volume = excluded.volume, enabled = excluded.enabled,
				priority = excluded.priority, updated_at = excluded.updated_at`,
			v.ID, v.Name, v.SourceName, dests, v.MixMode, v.Volume, v.Enabled, v.Priority, ts, ts); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// RestoreConfig replaces the stored configuration with an exact snapshot,
// including pairing keys, sleep timers and timestamps. It is used to roll
// back an import whose running adapters could not all be started.
func (db *DB) RestoreConfig(ctx context.Context, servers []*Server, clients []*Client, routes []*Route) error {
	tx, err := db.conn.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	for _, table := range []string{"routes", "clients", "servers"} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+table); err != nil {
			return err
		}
	}
	for _, v := range servers {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO servers (id, name, protocol, enabled, config, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?)`,
			v.ID, v.Name, v.Protocol, v.Enabled, v.Config, v.CreatedAt, v.UpdatedAt); err != nil {
			return err
		}
	}
	for _, v := range clients {
		var sleep any
		if v.SleepAt != nil {
			sleep = v.SleepAt.UTC()
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO clients (id, name, protocol, address, enabled, config, volume, sleep_at, pairing, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			v.ID, v.Name, v.Protocol, v.Address, v.Enabled, v.Config, v.Volume, sleep, v.Pairing,
			v.CreatedAt, v.UpdatedAt); err != nil {
			return err
		}
	}
	for _, v := range routes {
		dests, err := encodeNames(v.DestNames)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO routes (id, name, source_name, dest_names, mix_mode, volume, enabled, priority, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
			v.ID, v.Name, v.SourceName, dests, v.MixMode, v.Volume, v.Enabled, v.Priority,
			v.CreatedAt, v.UpdatedAt); err != nil {
			return err
		}
	}
	return tx.Commit()
}
