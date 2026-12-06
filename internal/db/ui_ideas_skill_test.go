package db_test

import (
	"database/sql"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/db"
	"github.com/stretchr/testify/require"
)

// The ui-ideas skill runs queries.sql against anvil.db through the sqlite3
// CLI, outside Go, so this keeps it from drifting from the schema.
const uiIdeasQueries = "../../.agents/skills/ui-ideas/queries.sql"

func TestUIIdeasSkillQueriesRun(t *testing.T) {
	dir := t.TempDir()
	pool, err := db.Connect(t.Context(), dir)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, db.Release(dir)) })

	// The queries build TEMP tables, which belong to one connection.
	conn, err := pool.Conn(t.Context())
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, conn.Close()) })

	now := time.Now().Add(-time.Hour).Unix()
	seed := []string{
		`INSERT INTO sessions (id, title, created_at, updated_at, working_dir)
		 VALUES ('s1', 'Fix the queue pill', ?1, ?1, '/home/u/repo')`,
		`INSERT INTO sessions (id, title, created_at, updated_at, working_dir)
		 VALUES ('bench', 'Benchmark run', ?1, ?1, '/tmp/bench')`,
		`INSERT INTO messages (id, session_id, role, parts, created_at, updated_at) VALUES
		 ('m1', 's1', 'user', '[{"type":"text","data":{"text":"fix the queue pill"}}]', ?1, ?1),
		 ('m2', 's1', 'assistant', '[{"type":"finish","data":{"reason":"canceled"}}]', ?1 + 10, ?1 + 10),
		 ('m3', 's1', 'user', '[{"type":"text","data":{"text":"continue"}}]', ?1 + 20, ?1 + 20),
		 ('m4', 's1', 'user', '[{"type":"text","data":{"text":"<command_expansion command=\"/wrap\">then land it"}}]', ?1 + 30, ?1 + 30),
		 ('m5', 'bench', 'user', '[{"type":"text","data":{"text":"continue"}}]', ?1, ?1)`,
		`INSERT INTO permission_decisions (id, session_id, tool_name, decided_by, verdict, created_at)
		 VALUES ('p1', 's1', 'bash', 'human', 'allow', ?1)`,
	}
	for _, stmt := range seed {
		_, err := conn.ExecContext(t.Context(), stmt, now)
		require.NoError(t, err)
	}

	src, err := os.ReadFile(uiIdeasQueries)
	require.NoError(t, err)
	// Windows checkouts may convert queries.sql to CRLF line endings.
	text := strings.ReplaceAll(string(src), "\r\n", "\n")
	var lines []string
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.HasPrefix(line, ".") {
			lines = append(lines, line)
		}
	}

	args := []any{sql.Named("days", 60), sql.Named("home", "/home/u")}
	got := map[string]string{}
	for stmt := range strings.SplitSeq(strings.Join(lines, "\n"), ";\n") {
		if strings.TrimSpace(stripComments(stmt)) == "" {
			continue
		}
		if strings.HasPrefix(strings.TrimSpace(stripComments(stmt)), "CREATE") {
			_, err := conn.ExecContext(t.Context(), stmt, args...)
			require.NoError(t, err, stmt)
			continue
		}
		func() {
			rows, err := conn.QueryContext(t.Context(), stmt, args...)
			require.NoError(t, err, stmt)
			defer rows.Close()
			for rows.Next() {
				var metric string
				var value any
				require.NoError(t, rows.Scan(&metric, &value), stmt)
				got[metric] = toString(value)
			}
			require.NoError(t, rows.Err(), stmt)
		}()
	}

	require.Equal(t, "1", got["sessions"], "the /tmp benchmark session is not a person's")
	require.Equal(t, "3", got["prompts"])
	require.Equal(t, "2", got["prompts_typed"], "the /wrap expansion is not typed text")
	require.Equal(t, "1", got["ask_continue"])
	require.Equal(t, "0", got["ask_land"], "text inside a command expansion is not an ask")
	require.Equal(t, "1", got["turn_end_canceled"])
	require.Equal(t, "1", got["workdir ~/repo"])
	require.Equal(t, "1", got["permission_by_human"])
}

func stripComments(stmt string) string {
	var kept []string
	for line := range strings.SplitSeq(stmt, "\n") {
		if !strings.HasPrefix(strings.TrimSpace(line), "--") {
			kept = append(kept, line)
		}
	}
	return strings.Join(kept, "\n")
}

func toString(value any) string {
	if b, ok := value.([]byte); ok {
		return string(b)
	}
	return fmt.Sprint(value)
}
