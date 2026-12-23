// Package termstatus tells the terminal a TUI window runs in what the
// window is doing and how to reopen it, through the Program Status
// (OSC 7501, https://www.superlogical.com/rex/docs/build/program-status) and
// Program Resume (OSC 7577,
// https://www.superlogical.com/rex/docs/build/program-resume) protocols,
// which Rex implements and other terminals ignore.
package termstatus

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/Broderick-Westrope/anvil/internal/session"
	"github.com/charmbracelet/x/ansi"
)

// Status is what the window is doing.
type Status string

const (
	StatusIdle    Status = "idle"
	StatusWorking Status = "working"
	StatusBlocked Status = "blocked"
	statusDone    Status = "done"
)

// State is one snapshot of the window.
type State struct {
	Status       Status
	Message      string // Why the window is blocked; only sent when blocked.
	SessionID    string // Displayed session; empty before one exists.
	SessionTitle string // Displayed session title; empty when untitled.
}

const (
	app = "anvil"
	// The protocol's caps on decoded free text.
	maxTitleBytes   = 192
	maxMessageBytes = 2048
)

const statusClear = "\x1b]7501;state=clear\x1b\\"

func statusReport(s State) string {
	pairs := []string{"state=" + string(s.Status), "app=" + app}
	if s.Status == StatusBlocked {
		pairs = append(pairs, "kind=permission")
		if msg := clip(clean(s.Message), maxMessageBytes); msg != "" {
			pairs = append(pairs, "msg="+encode(msg))
		}
	}
	if title := clip(clean(s.SessionTitle), maxTitleBytes); title != "" {
		pairs = append(pairs, "title="+encode(title))
	}
	return "\x1b]7501;" + strings.Join(pairs, ":") + "\x1b\\"
}

func resumeArgs(sessionID string, chief bool) []string {
	if chief {
		return session.ChiefResumeArgs()
	}
	if sessionID == "" || strings.ContainsFunc(sessionID, unicode.IsControl) {
		return nil
	}
	return session.ResumeArgs(sessionID)
}

// resumeReport is the OSC 7577 report registering argv, or clearing this
// process's record when argv is nil. Its mac proves the window knows the
// token without sending it.
func resumeReport(token string, pid int, now time.Time, argv []string) string {
	body := "pid=" + strconv.Itoa(pid) + ":time=" + strconv.FormatInt(now.Unix(), 10)
	if argv == nil {
		body += ":clear=1"
	} else {
		encoded := make([]string, len(argv))
		for i, arg := range argv {
			encoded[i] = encode(arg)
		}
		body += ":argv=" + strings.Join(encoded, ",")
	}
	sum := sha256.Sum256([]byte(body + ":" + token))
	return "\x1b]7577;" + body + ":mac=" + hex.EncodeToString(sum[:]) + "\x1b\\"
}

func encode(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

// clean makes text safe for the protocols, which refuse a whole report
// whose decoded text holds a control character.
func clean(s string) string {
	cleaned := strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, ansi.Strip(s))
	return strings.Join(strings.Fields(cleaned), " ")
}

func clip(s string, n int) string {
	for len(s) > n {
		_, size := utf8.DecodeLastRuneInString(s)
		s = s[:len(s)-size]
	}
	return s
}
