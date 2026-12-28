// Package engine opisuje, czego junk-db wymaga od silnika bazy.
package engine

import (
	"context"
	"io"
)

type Secret struct {
	Super string `json:"super"`
	Repl  string `json:"repl"`
	App   string `json:"app"`
}

type Replica struct {
	Name      string
	Streaming bool
	Sync      bool
	Lag       int64
}

type Status struct {
	Standby   bool
	LSN       int64  // ile zmian ten serwer ma u siebie
	Receiving bool   // kopia dostaje zmiany na bieżąco
	Semi      bool   // MariaDB: kopia potwierdza zapisy, główny na nie czeka
	Clients   int    // MariaDB: ile kopii potwierdza zapisy
	Writable  bool   // MongoDB: przyjęła już rolę głównego
	Loading   bool   // MongoDB: kopia pobiera całość
	Sync      string // PostgreSQL i MongoDB: na którą kopię czeka główny
	Replicas  []Replica
}

type Engine interface {
	Sock() string
	HasData() bool
	IsStandby() bool // dane są kopią, a nie byłym głównym
	Running() bool
	Init(ctx context.Context) error
	// Start: sync to kopia, na którą główny ma czekać od pierwszego zapisu.
	Start(ctx context.Context, sync string) error
	Stop(mode string) error
	Promote(ctx context.Context) error
	Clone(ctx context.Context) error
	Rewind(ctx context.Context) error
	Status(ctx context.Context) (Status, error)
	// SetSync: PostgreSQL i MongoDB dostają nazwę kopii, MariaDB tylko „czekaj / nie czekaj”.
	SetSync(ctx context.Context, sync string) error
	// Follow ustawia, czy ta kopia ma potwierdzać zapisy.
	Follow(ctx context.Context, semi bool) error
	// Backup zapisuje spójną całość działającej bazy, Restore ją rozpakowuje.
	Backup(ctx context.Context, w io.Writer) error
	Restore(ctx context.Context, r io.Reader) error
}
