package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"slices"
	"strings"
	"sync"

	"github.com/pressly/goose/v3"
)

// schema is what the migrations leave in a database: each table's
// columns, and the CREATE statements of its tables and indexes.
type schema struct {
	tables  map[string]table
	indexes map[string]string
}

type table struct {
	create  string
	columns map[string]column
}

type column struct {
	name, typ string
	notNull   bool
	dflt      sql.NullString
}

var (
	referenceOnce sync.Once
	reference     schema
	referenceErr  error
)

// referenceSchema is the schema of a new database migrated with FS,
// built once per process.
func referenceSchema(ctx context.Context) (schema, error) {
	referenceOnce.Do(func() {
		reference, referenceErr = buildReference(context.WithoutCancel(ctx))
	})
	return reference, referenceErr
}

func buildReference(ctx context.Context) (schema, error) {
	conn, err := openDB(":memory:")
	if err != nil {
		return schema{}, err
	}
	defer conn.Close()
	// One connection, so every query sees the same in-memory database.
	conn.SetMaxOpenConns(1)
	migrations, err := fs.Sub(FS, "migrations")
	if err != nil {
		return schema{}, err
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations, goose.WithAllowOutofOrder(true))
	if err != nil {
		return schema{}, fmt.Errorf("prepare the reference migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return schema{}, fmt.Errorf("migrate the reference database: %w", err)
	}
	return readSchema(ctx, conn)
}

func readSchema(ctx context.Context, conn *sql.DB) (schema, error) {
	rows, err := conn.QueryContext(ctx, `SELECT type, name, ifnull(sql, '') FROM sqlite_master
		WHERE type IN ('table', 'index') AND name NOT LIKE 'sqlite_%' AND name != 'goose_db_version'`)
	if err != nil {
		return schema{}, fmt.Errorf("read the schema: %w", err)
	}
	s := schema{tables: map[string]table{}, indexes: map[string]string{}}
	for rows.Next() {
		var kind, name, create string
		if err := rows.Scan(&kind, &name, &create); err != nil {
			rows.Close()
			return schema{}, fmt.Errorf("read the schema: %w", err)
		}
		if kind == "table" {
			s.tables[name] = table{create: create}
		} else if create != "" {
			s.indexes[name] = create
		}
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return schema{}, fmt.Errorf("read the schema: %w", err)
	}
	for name, t := range s.tables {
		if t.columns, err = readColumns(ctx, conn, name); err != nil {
			return schema{}, err
		}
		s.tables[name] = t
	}
	return s, nil
}

func readColumns(ctx context.Context, conn *sql.DB, tableName string) (map[string]column, error) {
	rows, err := conn.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value FROM pragma_table_info(?)`, tableName)
	if err != nil {
		return nil, fmt.Errorf("read the columns of %s: %w", tableName, err)
	}
	defer rows.Close()
	columns := map[string]column{}
	for rows.Next() {
		var c column
		if err := rows.Scan(&c.name, &c.typ, &c.notNull, &c.dflt); err != nil {
			return nil, fmt.Errorf("read the columns of %s: %w", tableName, err)
		}
		columns[c.name] = c
	}
	return columns, rows.Err()
}

// RepairSchema adds the tables, columns and indexes the migrations define
// but conn lacks. goose never reruns a migration it has recorded, so one
// edited after any build applied it, a branch build included, since every
// build migrates the same database, would otherwise never reach it. It
// runs on every open, and on a host's database before it drains for a
// restart.
func RepairSchema(ctx context.Context, conn *sql.DB) error {
	want, err := referenceSchema(ctx)
	if err != nil {
		return err
	}
	have, err := readSchema(ctx, conn)
	if err != nil {
		return err
	}
	var repairs []string
	for _, name := range sortedKeys(want.tables) {
		wantTable := want.tables[name]
		haveTable, ok := have.tables[name]
		if !ok {
			repairs = append(repairs, wantTable.create)
			continue
		}
		for _, col := range sortedKeys(wantTable.columns) {
			if _, ok := haveTable.columns[col]; !ok {
				repairs = append(repairs, addColumn(name, wantTable.columns[col]))
			}
		}
	}
	for _, name := range sortedKeys(want.indexes) {
		if _, ok := have.indexes[name]; !ok {
			repairs = append(repairs, want.indexes[name])
		}
	}
	for _, stmt := range repairs {
		if _, err := conn.ExecContext(ctx, stmt); err != nil {
			return fmt.Errorf("repair the schema with %q: %w", stmt, err)
		}
		slog.Warn("Repaired the database schema an edited migration left behind", "statement", stmt)
	}
	return nil
}

func addColumn(tableName string, c column) string {
	stmt := fmt.Sprintf("ALTER TABLE %s ADD COLUMN %s %s", quoteIdent(tableName), quoteIdent(c.name), c.typ)
	if c.notNull {
		stmt += " NOT NULL"
	}
	if c.dflt.Valid {
		stmt += " DEFAULT " + c.dflt.String
	}
	return stmt
}

func quoteIdent(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
