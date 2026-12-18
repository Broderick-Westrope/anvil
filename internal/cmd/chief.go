package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Broderick-Westrope/anvil/internal/config"
	"github.com/Broderick-Westrope/anvil/internal/hosts"
	"github.com/Broderick-Westrope/anvil/internal/lock"
	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/Broderick-Westrope/anvil/internal/workspace/apiserver"
)

// errChiefRunning refuses --chief while another process holds the lease.
var errChiefRunning = errors.New("chief already running")

// chiefHolder says which process holds the chief lease, so a refused
// --chief can point the user at it. The chief session lives only in the
// database.
type chiefHolder struct {
	Pid        int       `json:"pid"`
	StartedAt  time.Time `json:"started_at"`
	WorkingDir string    `json:"working_dir"`
	HerdrPane  string    `json:"herdr_pane,omitempty"`
	// ClientPanes are the Herdr panes of the clients attached to the chief
	// host, most recently focused first.
	ClientPanes []string `json:"client_panes,omitempty"`
}

// chiefLease is this process's hold on locks/chief.lock. The kernel drops
// the lock when the process ends, crash or exec included, since the file is
// opened close-on-exec, unless a host's restart passes it across its exec.
type chiefLease struct {
	held       *lock.Held
	release    func()
	holderPath string
	// holder is what record last wrote.
	holder chiefHolder
}

// takeChiefLease takes the chief lease in dataDir, or fails with
// errChiefRunning naming the holder.
func takeChiefLease(dataDir string) (*chiefLease, error) {
	return holdChiefLease(dataDir, 0)
}

// holdChiefLease takes the chief lease in dataDir, or adopts it as passedFD
// when a restart passed it (0 when none).
func holdChiefLease(dataDir string, passedFD int) (*chiefLease, error) {
	holderPath := filepath.Join(dataDir, "chief.json")
	runDir := apiserver.RunDir(dataDir)
	var held *lock.Held
	var err error
	if passedFD != 0 {
		held, err = hosts.Adopt(runDir, hosts.ChiefKey, passedFD)
	} else {
		held, err = hosts.Claim(runDir, hosts.ChiefKey)
	}
	if errors.Is(err, hosts.ErrRunning) {
		return nil, chiefRunning(holderPath)
	}
	if err != nil {
		return nil, fmt.Errorf("take chief lease: %w", err)
	}
	return &chiefLease{held: held, release: held.Release, holderPath: holderPath}, nil
}

// record writes h as the holder, atomically so a refused --chief never
// reads half a file.
func (l *chiefLease) record(h chiefHolder) error {
	data, err := json.MarshalIndent(h, "", "  ")
	if err != nil {
		return fmt.Errorf("encode chief holder: %w", err)
	}
	if err := config.AtomicWriteFile(l.holderPath, data, 0o600); err != nil {
		return fmt.Errorf("write %s: %w", l.holderPath, err)
	}
	l.holder = h
	return nil
}

// recordClientPanes rewrites the holder with panes as its clients' panes.
func (l *chiefLease) recordClientPanes(panes []string) error {
	h := l.holder
	h.ClientPanes = panes
	return l.record(h)
}

// chiefRunning is the refusal of a second chief, naming the holder recorded
// at holderPath.
func chiefRunning(holderPath string) error {
	return fmt.Errorf("%w (%s); switch to that window or quit it first", errChiefRunning, describeChiefHolder(holderPath))
}

// readChiefHolder reads the holder recorded at path, reporting false when
// there is no usable record.
func readChiefHolder(path string) (chiefHolder, bool) {
	var h chiefHolder
	data, err := os.ReadFile(path)
	if err != nil || json.Unmarshal(data, &h) != nil || h.Pid == 0 {
		return chiefHolder{}, false
	}
	return h, true
}

func describeChiefHolder(path string) string {
	h, ok := readChiefHolder(path)
	if !ok {
		return "holder unknown"
	}
	where := fmt.Sprintf("pid %d, started %s, in %s", h.Pid, h.StartedAt.Format(hintTimeLayout), h.WorkingDir)
	switch {
	case len(h.ClientPanes) == 1:
		where += ", attached in herdr pane " + h.ClientPanes[0]
	case len(h.ClientPanes) > 1:
		where += ", attached in herdr panes " + strings.Join(h.ClientPanes, ", ")
	case h.HerdrPane != "":
		where += ", herdr pane " + h.HerdrPane
	}
	return where
}

// chiefTitle names a new chief session until its first exchange titles it.
const chiefTitle = "Chief of staff"

// chiefFlags are the root flags that decide how a chief window starts.
type chiefFlags struct {
	chief, fresh, continueLast bool
	sessionID                  string
	// cwd is --cwd, which moves the chief session to that directory.
	cwd string
}

// validate refuses the flag combinations a chief can't honour. --session is
// checked against the chief session later, once the database is open.
func (f chiefFlags) validate() error {
	switch {
	case f.fresh && !f.chief:
		return errors.New("using --fresh requires --chief")
	case !f.chief:
		return nil
	case f.continueLast:
		return errors.New("can't use --chief with --continue: the chief always opens its own session")
	case f.fresh && f.sessionID != "":
		return errors.New("can't use --fresh with --session")
	}
	return nil
}

// openChiefSession returns the session marked as the chief, creating and
// marking one in workingDir when none is marked or f.fresh asks for a new
// one, and moving it to workingDir when f.cwd is set. --session is accepted
// only when it names the chief, so resume hints from before they dropped it
// keep working.
func openChiefSession(ctx context.Context, sessions session.Service, f chiefFlags, workingDir string) (session.Session, error) {
	sess, err := findChiefSession(ctx, sessions, f, workingDir)
	if err != nil || f.cwd == "" || sess.WorkingDir == workingDir {
		return sess, err
	}
	return sessions.SetWorkingDir(ctx, sess.ID, workingDir)
}

func findChiefSession(ctx context.Context, sessions session.Service, f chiefFlags, workingDir string) (session.Session, error) {
	if f.fresh {
		sess, err := sessions.CreateChiefSession(ctx, chiefTitle, workingDir)
		if errors.Is(err, session.ErrChiefHasOpenLeads) {
			return session.Session{}, fmt.Errorf("can't start a fresh chief: close the old chief's leads first, or they can't be resumed: %w", err)
		}
		return sess, err
	}
	marked, err := sessions.ChiefSessionID(ctx)
	if err != nil {
		return session.Session{}, err
	}
	if f.sessionID != "" {
		sess, err := resolveSessionID(ctx, sessions, f.sessionID)
		if err != nil {
			return session.Session{}, err
		}
		if sess.ID != marked {
			return session.Session{}, fmt.Errorf("can't open %s with --chief: it isn't the chief session; run anvil --chief without --session", f.sessionID)
		}
		return sess, nil
	}
	if marked != "" {
		sess, err := sessions.Get(ctx, marked)
		if err != nil {
			return session.Session{}, fmt.Errorf("open chief session %s: %w", marked, err)
		}
		return sess, nil
	}
	return sessions.CreateChiefSession(ctx, chiefTitle, workingDir)
}

// openChief takes the chief lease, or adopts it as passedFD from a
// restart, then resolves the chief session under it and records this
// process as the holder in herdrPane.
func openChief(ctx context.Context, dataDir string, f chiefFlags, herdrPane string, passedFD int) (*chiefLease, session.Session, error) {
	lease, err := holdChiefLease(dataDir, passedFD)
	if err != nil {
		return nil, session.Session{}, err
	}
	sess, err := resolveChiefSession(ctx, f)
	if err == nil {
		err = lease.record(chiefHolder{
			Pid: os.Getpid(), StartedAt: time.Now(), WorkingDir: sess.WorkingDir, HerdrPane: herdrPane,
		})
	}
	if err != nil {
		lease.release()
		return nil, session.Session{}, err
	}
	return lease, sess, nil
}
