# Fix #1: Silent Startup Hang Caused by `history.Open` Deadlock & Legacy `sessions` Schema

## Symptom

Running `./cleanrelay .` or `./cleanrelay` produced zero terminal output and hung indefinitely until interrupted with `Ctrl+C` (`^C`). Meanwhile, early subcommands such as `./cleanrelay -version` and `./cleanrelay -check-config` exited immediately with exit code `0`.

## Root Cause Analysis

Sending `SIGQUIT` to `./cleanrelay -no-open .` (`timeout -s QUIT 3s ./cleanrelay -no-open .`) captured a Go goroutine stack dump showing `goroutine 1` blocked on channel receive inside `(*Store).Close`:

```text
cleanrelay/internal/history.(*Store).Close(...)
    cleanrelay/internal/history/history.go:220
cleanrelay/internal/history.Open(...)
    cleanrelay/internal/history/history.go:142
main.runServer(...)
    cleanrelay/cmd/cleanrelay/main.go:228
```

Inspecting `internal/history/history.go` and the pre-existing `~/.cleanrelay/history.db` SQLite database revealed **two interacting bugs**:

### 1. Legacy `sessions` Table Schema Mismatch
The pre-existing `~/.cleanrelay/history.db` already contained a `sessions` table created with column names:
- `started_at_utc`
- `last_seen_at_utc`

However, `cleanRelay_Go`'s `initSchema` and `prepareStatements` in `internal/history/history.go` expect:
- `created_at`
- `last_seen_at`

Because `CREATE TABLE IF NOT EXISTS sessions (...)` is a no-op when `sessions` already exists, `initSchema` succeeded without migrating the legacy columns, and `s.prepareStatements()` subsequently failed when preparing `INSERT INTO sessions (..., created_at, last_seen_at, ...)`.

### 2. Deadlock on `Open()` Error Cleanup in `Store.Close()`
In `history.Open()`, the struct initialized `writeCh` and `writerDone` *before* calling `s.prepareStatements()`, and only launched `go s.writerLoop()` *after* `s.prepareStatements()` and `s.refreshCountersLocked()` succeeded.

When `s.prepareStatements()` returned an error:
1. `Open()` called `s.Close()`.
2. `Close()` closed `s.writeCh` and blocked forever on `<-done` (`s.writerDone`).
3. Because `go s.writerLoop()` had never been started, nothing ever closed `s.writerDone`.
4. Since `history.Open()` runs inside `main.runServer()` **before** `logStartup()` prints the startup banner, the binary hung silently with no output.

---

## Fixes Applied

### 1. Automatic Legacy `sessions` Schema Migration (`internal/history/history.go`)
Added `migrateSessionsSchema(db *sql.DB) error` and `tableColumns(db *sql.DB, table string) (map[string]bool, error)` invoked at the end of `initSchema(db)`:
- Inspects `PRAGMA table_info(sessions)`.
- If `started_at_utc` exists and `created_at` does not, runs:
  `ALTER TABLE sessions RENAME COLUMN started_at_utc TO created_at`
- If `last_seen_at_utc` exists and `last_seen_at` does not, runs:
  `ALTER TABLE sessions RENAME COLUMN last_seen_at_utc TO last_seen_at`

This preserves existing session rows in `~/.cleanrelay/history.db` while upgrading the table to the schema expected by `cleanRelay_Go`.

### 2. Deadlock-Free `Open()` / `Close()` Lifecycle (`internal/history/history.go`)
- Moved initialization of `s.writeCh` and `s.writerDone` in `Open()` to immediately before `go s.writerLoop()`, after `s.prepareStatements()` succeeds.
- Guarded the channel wait in `Close()` with `if ch != nil && done != nil { <-done }`.

Now, if `prepareStatements()` fails for any reason, `Close()` cleans up prepared statements and closes `s.db` without blocking, allowing `Open()` to return its error cleanly.

### 3. Regression Tests (`internal/history/history_test.go`)
Added two unit tests:
- `TestOpenMigratesLegacySessionsSchema`: creates a SQLite DB with legacy `started_at_utc` / `last_seen_at_utc` columns and an existing row, opens it with `history.Open`, and verifies `Sessions(10)` returns the preserved record with `CreatedAt`.
- `TestOpenPrepareFailureDoesNotDeadlock`: creates an incompatible `entries` table that forces `prepareStatements()` to fail and verifies `history.Open` returns an error within 2 seconds instead of deadlocking.

---

## Verification

All checks were run after the final edits:

1. **Package tests (with race detector):**
   - `go test -race -v ./internal/history` — all tests passed (`TestHistoryRecordAndRedaction`, `TestSanitizeFTSProperty`, `TestOpenMigratesLegacySessionsSchema`, `TestOpenPrepareFailureDoesNotDeadlock`, `FuzzSanitizeFTS`).
2. **Full Go build, vet, and race suite:**
   - `go build ./... && go vet ./... && go test -race ./...` — exited `0`; all packages with tests passed (`auth`, `cache`, `config`, `engine`, `execx`, `fsops`, `gate`, `history`, `inbox`, `mcpserver`, `safety`, `scheduler`, `security`, `sysinfo`, `telemetry`, `webui`).
3. **Code quality & complexity audit + release build:**
   - `make audit` (`lizard -C 10 -w -x "*/vendor/*" -x "*/dist/*" cmd/ internal/`, `go vet ./...`, `tsc --noEmit`) — exited `0` with no warnings.
   - `make release` (`CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o cleanrelay ./cmd/cleanrelay`) — rebuilt `./cleanrelay`.
4. **Live startup verification against `~/.cleanrelay/history.db`:**
   - `timeout -s INT 2s ./cleanrelay -no-open -no-tunnel -no-qr .` — printed the `cleanRelay_Go v4.0.0` banner, workspace/dashboard URLs, and shut down cleanly on `SIGINT`.

---

## Lessons Learned

- **Never initialize async-worker shutdown channels before the worker goroutine is spawned** (or explicitly track whether the worker started), otherwise any early error-cleanup path calling `Close()` turns a recoverable error into an infinite hang.
- **`CREATE TABLE IF NOT EXISTS` alone is insufficient for schema evolution**: when sharing a default data directory (`~/.cleanrelay/history.db`) across versions, `initSchema` must inspect existing columns via `PRAGMA table_info(...)` and migrate legacy column names before preparing statements.
- **When a Go binary hangs silently at startup, `SIGQUIT` (`timeout -s QUIT ...`) is the fastest diagnostic**, immediately pinpointing the blocked goroutine and call stack without needing to modify code or recompile first.
