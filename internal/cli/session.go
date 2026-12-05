package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/sean2077/feishu-bot/internal/core"
	"github.com/sean2077/feishu-bot/internal/gateway"
	"github.com/sean2077/feishu-bot/internal/native"
	"github.com/sean2077/feishu-bot/internal/process"
	"github.com/sean2077/feishu-bot/internal/store"
	"github.com/sean2077/feishu-bot/internal/workspace"
)

const sessionHelp = `Resume an existing gateway session in the local native terminal.

Usage:
  feishu-bot session run --session FULL_GATEWAY_SESSION_ID [--config PATH] [--env-file PATH]

Stop the gateway first (daemon stop, or stop its foreground run). Copy the full
gateway session ID from /sessions; native IDs and ambiguous names are not accepted.
The local command holds gateway.lock and owns the native process tree until exit.
The saved cwd, configuration identity and applied model profile must still match.
Queued or unfinished inputs/actions/approvals block handoff; uncertain records
are reported but kept as evidence.
Native TUI permission prompts are answered locally. Feishu tools and project action
relays are unavailable, and local output is not forwarded to Feishu. Local usage is
marked outside gateway coverage. After exit, restart the gateway to continue there.
`

func parseSession(args []string, o Options) (Options, error) {
	seen := map[string]bool{}
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--help" || arg == "-h" {
			o.Command = "help"
			o.Subcommand = "session"
			return o, nil
		}
		matched := false
		for name, dst := range map[string]*string{"--session": &o.SessionID, "--config": &o.ConfigPath, "--env-file": &o.EnvFile} {
			if arg == name || strings.HasPrefix(arg, name+"=") {
				if err := mark(seen, name); err != nil {
					return o, err
				}
				value, _, err := takeValue(args, &i, arg, name)
				if err != nil {
					return o, err
				}
				*dst = value
				matched = true
				if name == "--config" {
					o.ConfigExplicit = true
				}
				break
			}
		}
		if !matched {
			return o, errors.New("unexpected option; see feishu-bot session --help")
		}
	}
	if o.SessionID == "" || len(o.SessionID) > 64 {
		return o, errors.New("session run requires --session FULL_GATEWAY_SESSION_ID")
	}
	return resolveOptions(&o)
}

// A runner calls commit after its local launch checks and before starting the
// native process. Returning without commit leaves the chat selection unchanged.
type localSessionRunner func(ctx context.Context, c core.Config, r core.Room, s core.Session, w core.Workspace, commit func() error) error

func runLocalSession(ctx context.Context, c core.Config, o Options, out, errOut io.Writer) error {
	return runSessionWith(ctx, c, o, out, func(ctx context.Context, c core.Config, r core.Room, s core.Session, w core.Workspace, commit func() error) error {
		return native.Interactive(ctx, c, r, s, w, os.Stdin, out, errOut, commit)
	})
}

// adoptedSessionHeld reports whether a local terminal still owns the adopted
// native session. An unreadable start time stays conservative: only a
// confirmed different start time proves PID reuse.
func adoptedSessionHeld(record store.AdoptedTopic) bool {
	if record.HolderPID <= 0 || !process.Alive(record.HolderPID) {
		return false
	}
	if record.HolderStarted != 0 {
		if started, ok := process.StartTime(record.HolderPID); ok && started != record.HolderStarted {
			return false
		}
	}
	return true
}

// The existing data-directory lock is the handoff lease. There is never a live
// gateway plus a terminal writer, and unconfirmed descendants retain the lock.
func runSessionWith(ctx context.Context, c core.Config, o Options, out io.Writer, run localSessionRunner) (result error) {
	if err := ctx.Err(); err != nil {
		return err
	}
	dbPath := filepath.Join(c.DataDir, "gateway.sqlite")
	if info, err := os.Stat(dbPath); err != nil || !info.Mode().IsRegular() {
		return errors.New("existing gateway state is required for local handoff")
	}
	unlock, err := workspace.Lock(c.DataDir)
	if err != nil {
		return fmt.Errorf("stop the gateway before local handoff: %w", err)
	}
	confirmed := true
	defer func() {
		// Workspace preparation can own a process tree before the native TUI
		// starts. An unconfirmed setup exit retains the same handoff lease.
		if confirmed && !errors.Is(result, process.ErrUnconfirmed) {
			result = errors.Join(result, unlock())
		}
	}()
	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer func() { result = errors.Join(result, st.Close()) }()
	var s core.Session
	var cc sql.NullString
	if err = st.DB.QueryRowContext(ctx, "SELECT id,room,cc,state,created,harness FROM sessions WHERE id=?", o.SessionID).Scan(&s.ID, &s.RoomKey, &cc, &s.State, &s.CreatedAt, &s.Harness); err != nil {
		return errors.New("full gateway session ID was not found")
	}
	s.CCID = cc.String
	if s.CCID == "" {
		return errors.New("session has no native identity; first establish it through Feishu")
	}
	r, ok := gateway.RoomFromKey(c, s.RoomKey)
	if !ok {
		return errors.New("session room is no longer authorized by this configuration")
	}
	if r.DMUser != "" && r.Thread != "" {
		record, found, e := st.AdoptedTopicByRoom(s.RoomKey)
		if e != nil || !found || record.Root != r.Thread || record.State != store.AdoptedOpen {
			return errors.New("adopted topic session is no longer open or recorded")
		}
		if record.Session == s.ID && record.EffectiveHarness() != "claude" && !record.OfflineTakeover {
			return errors.New("first confirm local handoff with the gateway: re-register the agy profile or explicitly release the Codex thread with attach --holder-pid 0")
		}
		if record.Session == s.ID && record.EffectiveHarness() != "claude" {
			if entry, _, live := native.FindLivePaneEntry("", record.EffectiveHarness(), s.CCID, 0, 0); live {
				return fmt.Errorf("native session is still held by terminal PID %d", entry.PID)
			}
		}
		if record.HolderPID > 0 && adoptedSessionHeld(record) {
			return fmt.Errorf("adopted session is still held by local terminal PID %d; exit it or /stop the topic before local handoff", record.HolderPID)
		}
		work, e := workspace.PhysicalDirectory(record.Work)
		if e != nil || !c.AdoptWorkAllowed(r.DMUser, work) {
			return errors.New("adopted session working directory is no longer allowed")
		}
		r.WorkspaceCWD = work
	}
	var outstanding, uncertain int
	if err = st.DB.QueryRowContext(ctx, `SELECT
 (SELECT count(*) FROM inbox WHERE room=? AND status IN ('queued','sent','consumed'))+
 (SELECT count(*) FROM requests WHERE room=? AND state='pending')+
 (SELECT count(*) FROM action_runs WHERE room=? AND state NOT IN ('done','failed','uncertain'))+
 (SELECT count(*) FROM outbox WHERE room=? AND state NOT IN ('done','cancelled','acknowledged')),
 (SELECT count(*) FROM inbox WHERE room=? AND status='uncertain')+
 (SELECT count(*) FROM action_runs WHERE room=? AND state='uncertain')`, r.Key, r.Key, r.Key, r.Key, r.Key, r.Key).Scan(&outstanding, &uncertain); err != nil {
		return err
	}
	if outstanding > 0 {
		return errors.New("session room has pending inputs, outputs, approvals or actions; resolve them before local handoff")
	}
	// Uncertain records have no later resolution. They remain evidence and are
	// never replayed, but they must not block every future handoff.
	if uncertain > 0 {
		if _, err = fmt.Fprintf(out, "Note: %d earlier input/action result(s) in this chat remain uncertain; they are kept as evidence and not replayed.\n", uncertain); err != nil {
			return err
		}
	}
	prefs, err := st.Preferences(r.Key, s.ID)
	if err != nil {
		return err
	}
	if prefs.RequestedProfile != nil {
		return errors.New("apply or clear the pending model selection in Feishu before local handoff")
	}
	s.Profile = prefs.Profile
	p, ok := c.Project(r.ProjectID)
	if !ok {
		return errors.New("configured project was not found")
	}
	if !p.AllowsHarness(s.Harness) {
		return errors.New("this project no longer enables the session harness")
	}
	w, err := workspace.PrepareContext(ctx, c, r, s, p)
	if err != nil {
		return err
	}
	if err = st.BindLaunchIdentity(s, w, r.WorkingDirectory(p) != ""); err != nil {
		return err
	}
	s.State = "open"
	previous := ""
	if err = st.DB.QueryRowContext(ctx, "SELECT id FROM sessions WHERE room=? AND state='open'", r.Key).Scan(&previous); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return err
	}
	committed := false
	undoStart := func() error { return nil }
	commit := func() error {
		// Select the session and mark local usage only after the launch checks
		// pass, so a start that fails early never switches the chat's session.
		if committed {
			return nil
		}
		if _, err := st.Resume(r.Key, s.ID); err != nil {
			return err
		}
		var priorUnknown sql.NullInt64
		if err := st.DB.QueryRowContext(ctx, "SELECT prior_unknown FROM usage_coverage WHERE session=?", s.ID).Scan(&priorUnknown); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return rollbackSelection(st, r.Key, previous, s.ID, err)
		}
		// Any later failure prevents the start, so undo the selection and the
		// usage marker here.
		rollback := func(cause error) error {
			return rollbackSelection(st, r.Key, previous, s.ID, errors.Join(cause, restorePriorUnknown(st, s.ID, priorUnknown)))
		}
		undoStart = func() error {
			return restorePriorUnknown(st, s.ID, priorUnknown)
		}
		// Native local turns are not observed by the gateway's SDK result ledger.
		if _, err := st.DB.ExecContext(ctx, "UPDATE usage_coverage SET prior_unknown=1 WHERE session=?", s.ID); err != nil {
			return rollback(err)
		}
		if _, err := st.DB.ExecContext(ctx, "INSERT INTO audit(at,room,event,detail) VALUES(?,?,'local_session_started',?)", time.Now().UnixMilli(), r.Key, sessionDetail(core.Args{"session": s.ID, "nativeSessionId": s.CCID})); err != nil {
			return rollback(err)
		}
		if _, err := fmt.Fprintf(out, "Local session %s; gateway remains locked until native exit is confirmed.\n", s.ID); err != nil {
			return rollback(err)
		}
		committed = true
		return nil
	}
	result = run(ctx, c, r, s, w, commit)
	confirmed = !errors.Is(result, process.ErrUnconfirmed)
	if !committed {
		return result
	}
	if errors.Is(result, process.ErrNotStarted) && confirmed {
		// The terminal never ran, so restore the chat's previous selection
		// instead of leaving a switch that nothing used.
		restore := previous
		if restore == "" {
			restore = s.ID
		}
		if restore != s.ID {
			if _, err := st.Resume(r.Key, restore); err != nil {
				result = errors.Join(result, err)
			}
		}
		result = errors.Join(result, undoStart())
		_, auditErr := st.DB.Exec("INSERT INTO audit(at,room,event,detail) VALUES(?,?,'local_session_finished',?)", time.Now().UnixMilli(), r.Key, sessionDetail(core.Args{"session": s.ID, "state": "not_started", "restored": restore}))
		return errors.Join(result, auditErr)
	}
	state := "exited"
	if result != nil {
		state = "failed"
	}
	if !confirmed {
		state = "termination_unconfirmed"
	}
	_, auditErr := st.DB.Exec("INSERT INTO audit(at,room,event,detail) VALUES(?,?,'local_session_finished',?)", time.Now().UnixMilli(), r.Key, sessionDetail(core.Args{"session": s.ID, "state": state}))
	result = errors.Join(result, auditErr)
	if confirmed {
		_, _ = fmt.Fprintln(out, "Local session ended. Restart the gateway to continue the selected session in Feishu.")
	}
	return result
}

func sessionDetail(v core.Args) string { data, _ := json.Marshal(v); return string(data) }

// rollbackSelection reopens the chat's previous session after a local start
// that will not run, and returns cause joined with any rollback failure.
func rollbackSelection(st *store.Store, room, previous, selected string, cause error) error {
	if previous != "" && previous != selected {
		if _, err := st.Resume(room, previous); err != nil {
			return errors.Join(cause, err)
		}
	}
	return cause
}

// restorePriorUnknown reverts the local-usage marker set for a start that never
// ran. A session without a coverage row is left without one.
func restorePriorUnknown(st *store.Store, session string, previous sql.NullInt64) error {
	if !previous.Valid {
		return nil
	}
	_, err := st.DB.Exec("UPDATE usage_coverage SET prior_unknown=? WHERE session=?", previous.Int64, session)
	return err
}
