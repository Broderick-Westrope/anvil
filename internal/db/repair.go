package db

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/pressly/goose/v3"
)

// schema is what the migrations leave in a database: each table's
// columns and CREATE statement, by name.
type schema map[string]table

type table struct {
	create  string
	columns map[string]column
}

type column struct {
	name, typ string
	notNull   bool
	dflt      sql.NullString
}

type querier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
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
		return nil, err
	}
	defer conn.Close()
	// One connection, so every query sees the same in-memory database.
	conn.SetMaxOpenConns(1)
	migrations, err := fs.Sub(FS, "migrations")
	if err != nil {
		return nil, err
	}
	provider, err := goose.NewProvider(goose.DialectSQLite3, conn, migrations, goose.WithAllowOutofOrder(true))
	if err != nil {
		return nil, fmt.Errorf("prepare the reference migrations: %w", err)
	}
	if _, err := provider.Up(ctx); err != nil {
		return nil, fmt.Errorf("migrate the reference database: %w", err)
	}
	return readSchema(ctx, conn)
}

func readSchema(ctx context.Context, q querier) (schema, error) {
	s, err := readTables(ctx, q)
	if err != nil {
		return nil, fmt.Errorf("read the schema: %w", err)
	}
	for name, t := range s {
		if t.columns, err = readColumns(ctx, q, name); err != nil {
			return nil, err
		}
		s[name] = t
	}
	return s, nil
}

func readTables(ctx context.Context, q querier) (schema, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, sql FROM sqlite_master
		WHERE type = 'table' AND name NOT LIKE 'sqlite_%' AND name != 'goose_db_version'`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	s := schema{}
	for rows.Next() {
		var name, create string
		if err := rows.Scan(&name, &create); err != nil {
			return nil, err
		}
		s[name] = table{create: create}
	}
	return s, rows.Err()
}

func readColumns(ctx context.Context, q querier, tableName string) (map[string]column, error) {
	rows, err := q.QueryContext(ctx, `SELECT name, type, "notnull", dflt_value FROM pragma_table_info(?)`, tableName)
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

// RepairSchema adds the tables and columns the migrations define but conn
// lacks. goose never reruns a migration it has recorded, so one edited
// after any build applied it, a branch build included, since every build
// migrates the same database, would otherwise never reach it.
//
// It runs in one transaction, so a process opening the database meanwhile
// can't add the same column between the read and the repair. It adds what
// it can and then fails naming the columns it can't add: a NOT NULL one
// without a default, or one with an expression default. Indexes are left
// alone: a missing one only slows queries, and building it on a large
// table would hold the database.
func RepairSchema(ctx context.Context, conn *sql.DB) error {
	want, err := referenceSchema(ctx)
	if err != nil {
		return err
	}
	tx, err := conn.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("repair the schema: %w", err)
	}
	have, err := readSchema(ctx, tx)
	if err != nil {
		return errors.Join(err, tx.Rollback())
	}
	repairs, unrepairable := plan(want, have)
	for _, stmt := range repairs {
		if _, err := tx.ExecContext(ctx, stmt); err != nil {
			return errors.Join(fmt.Errorf("repair the schema with %q: %w", stmt, err), tx.Rollback())
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("repair the schema: %w", err)
	}
	for _, stmt := range repairs {
		slog.Warn("Repaired the database schema an edited migration left behind", "statement", stmt)
	}
	if len(unrepairable) > 0 {
		return fmt.Errorf("the database lacks columns Anvil can't add: %s", strings.Join(unrepairable, ", "))
	}
	return nil
}

// plan lists the statements that add what have lacks of want, and the
// columns it lacks that can't be added.
func plan(want, have schema) (repairs, unrepairable []string) {
	for _, name := range sortedKeys(want) {
		wantTable := want[name]
		haveTable, ok := have[name]
		if !ok {
			repairs = append(repairs, wantTable.create)
			continue
		}
		for _, col := range sortedKeys(wantTable.columns) {
			if _, ok := haveTable.columns[col]; ok {
				continue
			}
			c := wantTable.columns[col]
			if addable(c) {
				repairs = append(repairs, addColumn(name, c))
			} else {
				unrepairable = append(unrepairable, name+"."+col)
			}
		}
	}
	return repairs, unrepairable
}

// literal matches a default ADD COLUMN takes as written: a number, a
// string or NULL. pragma_table_info gives an expression default without
// its parentheses, and ADD COLUMN refuses a non-constant one anyway.
var literal = regexp.MustCompile(`^(?i:[+-]?[0-9]+(\.[0-9]+)?|'([^']|'')*'|NULL|TRUE|FALSE)$`)

// addable reports whether ADD COLUMN can add c to a table with rows.
func addable(c column) bool {
	if !c.dflt.Valid {
		return !c.notNull
	}
	return literal.MatchString(c.dflt.String)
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
