package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"golang.org/x/term"
)

const (
	shellHistoryMax = 500
	shellConsumer   = "ndb-shell"
)

// errShellQuit ends the read loop (\q).
var errShellQuit = errors.New("quit")

// shell is one session of "ndb shell": a client, the output mode and the
// guards. It only builds requests to the routes of the HTTP API.
type shell struct {
	c     *apiClient
	shown string

	out    io.Writer
	errOut io.Writer

	// tty is true when the output is a terminal: tables and pretty JSON.
	tty bool

	// mode is "table", "json" (\x) or "ndjson" (\json).
	mode string

	yes      bool
	readOnly bool

	// sql is the SQL mode (\sql, -sql).
	sql bool

	// ask reads the answer of a confirm. It is nil with no terminal: a
	// command that must ask then fails.
	ask func(prompt string) (string, error)

	// watchContext is the context of one watch; Ctrl-C cancels it.
	watchContext func() (context.Context, context.CancelFunc)

	// colls caches the collection names per database; dbs the databases.
	colls map[string][]string
	dbs   []string
}

// runShell is "ndb shell [URL]".
func runShell(args []string) error {
	return shellMain(args, os.Stdin, os.Stdout, os.Stderr)
}

func shellMain(args []string, in io.Reader, out, errOut io.Writer) error {
	fl := flag.NewFlagSet("ndb shell", flag.ContinueOnError)

	cf := addConnFlags(fl)
	yes := fl.Bool("yes", false, "do not ask before drop, truncate and many-document writes")
	readOnly := fl.Bool("read-only", false, "refuse insert, update, delete, truncate and drop")
	file := fl.String("f", "", "run the commands of this file")
	keepGoing := fl.Bool("continue", false, "in a script, go on after an error (exit 1 at the end)")
	sqlMode := fl.Bool("sql", false, "start in SQL mode (\\sql)")

	var commands listFlag

	fl.Var(&commands, "c", "run this command (repeat it)")

	pos, err := parseInterspersed(fl, args)
	if err != nil {
		return err
	}

	if len(pos) > 1 {
		return errors.New("usage: ndb shell [URL] [-c cmd]... [-f file] [-sql] [-yes] [-read-only] [-continue] [-json]")
	}

	if len(pos) == 1 {
		if *cf.rawURL != "" {
			return errors.New("shell: give the URL once: as the argument or as -url")
		}

		*cf.rawURL = pos[0]
	}

	explicit := *cf.rawURL != "" || os.Getenv("NDB_URL") != ""

	t, err := cf.resolve(fl)
	if err != nil {
		return fmt.Errorf("shell: %w", err)
	}

	c, err := t.need()
	if err != nil {
		return fmt.Errorf("shell: %w", err)
	}

	if explicit && !c.alive() {
		return fmt.Errorf("shell: %w: nothing answers on %s", errNoDaemon, t.source)
	}

	s := &shell{
		c:            c,
		shown:        t.source,
		out:          out,
		errOut:       errOut,
		mode:         "table",
		yes:          *yes,
		readOnly:     *readOnly,
		sql:          *sqlMode,
		watchContext: interruptContext,
		colls:        map[string][]string{},
	}

	if *cf.asJSON {
		s.mode = "ndjson"
	}

	switch {
	case len(commands) > 0:
		sep := "\n"

		if s.sql {
			// A ; ends a SQL statement, so each -c is one statement.
			sep = ";\n"
		}

		return s.script(strings.NewReader(strings.Join(commands, sep)), *keepGoing)
	case *file != "":
		f, err := os.Open(*file)
		if err != nil {
			return fmt.Errorf("shell: %w", err)
		}

		defer f.Close()

		return s.script(f, *keepGoing)
	}

	inFile, inOK := in.(*os.File)
	outFile, outOK := out.(*os.File)

	if inOK && outOK && term.IsTerminal(int(inFile.Fd())) {
		s.tty = term.IsTerminal(int(outFile.Fd()))

		return s.interactive(inFile, outFile)
	}

	return s.script(in, *keepGoing)
}

// interruptContext ends on Ctrl-C (SIGINT).
func interruptContext() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt)
}

func (s *shell) database() string {
	if s.c.database == "" {
		return "default"
	}

	return s.c.database
}

func (s *shell) banner() string {
	return fmt.Sprintf("ndb %s · %s · db %s\ntype \\? for help, \\q to quit", version, s.shown, s.database())
}

// script runs one command per line (or more lines while a bracket is open).
// A # line is a comment. The first error stops it, unless keepGoing.
func (s *shell) script(src io.Reader, keepGoing bool) error {
	sc := bufio.NewScanner(src)

	sc.Buffer(make([]byte, 64*1024), 64*1024*1024)

	var buf strings.Builder

	failed, lineNo := 0, 0

	for sc.Scan() {
		lineNo++

		line := sc.Text()

		if buf.Len() == 0 {
			trimmed := strings.TrimSpace(line)

			if trimmed == "" || strings.HasPrefix(trimmed, "#") {
				continue
			}
		}

		buf.WriteString(line + "\n")

		if s.incomplete(buf.String()) {
			continue
		}

		err := s.exec(buf.String())
		buf.Reset()

		if errors.Is(err, errShellQuit) {
			break
		}

		if err == nil {
			continue
		}

		_, _ = fmt.Fprintln(s.errOut, shellErrorLine(err))

		failed++

		if !keepGoing {
			return fmt.Errorf("shell: line %d failed", lineNo)
		}
	}

	if err := sc.Err(); err != nil {
		return fmt.Errorf("shell: %w", err)
	}

	if buf.Len() > 0 && s.sqlLine(buf.String()) {
		if err := s.exec(buf.String()); err != nil && !errors.Is(err, errShellQuit) {
			_, _ = fmt.Fprintln(s.errOut, shellErrorLine(err))

			failed++
		}

		buf.Reset()
	}

	if buf.Len() > 0 {
		return errors.New("shell: the last command has an open bracket")
	}

	if failed > 0 {
		return fmt.Errorf("shell: %d commands failed", failed)
	}

	return nil
}

// ctrlCReader notes a Ctrl-C byte: x/term returns io.EOF for Ctrl-C and
// Ctrl-D alike, and Ctrl-C must only clear the line.
type ctrlCReader struct {
	r   io.Reader
	hit bool
}

func (c *ctrlCReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)

	for _, b := range p[:n] {
		if b == 3 {
			c.hit = true
		}
	}

	return n, err
}

// interactive is the read loop on a terminal.
func (s *shell) interactive(in, out *os.File) error {
	fd := int(in.Fd())
	keys := &ctrlCReader{r: in}
	t := term.NewTerminal(struct {
		io.Reader
		io.Writer
	}{keys, out}, "")

	if w, h, err := term.GetSize(int(out.Fd())); err == nil && w > 0 && h > 0 {
		_ = t.SetSize(w, h)
	}

	hist := openShellHistory()

	if hist != nil {
		t.History = hist
	}

	t.AutoCompleteCallback = s.complete

	readLine := func(prompt string) (string, error) {
		old, err := term.MakeRaw(fd)
		if err != nil {
			return "", err
		}

		defer func() { _ = term.Restore(fd, old) }()

		t.SetPrompt(prompt)

		return t.ReadLine()
	}

	s.ask = func(prompt string) (string, error) {
		if hist != nil {
			hist.paused = true

			defer func() { hist.paused = false }()
		}

		return readLine(prompt)
	}

	_, _ = fmt.Fprintln(out, s.banner())

	var buf strings.Builder

	for {
		prompt := s.prompt()

		if buf.Len() > 0 {
			prompt = "...> "
		}

		line, err := readLine(prompt)

		if errors.Is(err, io.EOF) && keys.hit {
			keys.hit = false

			buf.Reset()

			continue
		}

		if errors.Is(err, io.EOF) {
			_, _ = fmt.Fprintln(out)

			return nil
		}

		if err != nil {
			return err
		}

		if buf.Len() == 0 && strings.TrimSpace(line) == "" {
			continue
		}

		buf.WriteString(line + "\n")

		if s.incomplete(buf.String()) {
			continue
		}

		cmd := buf.String()
		buf.Reset()

		err = s.exec(cmd)

		if errors.Is(err, errShellQuit) {
			return nil
		}

		if err != nil {
			_, _ = fmt.Fprintln(out, shellErrorLine(err))
		}
	}
}

// shellErrorLine is "error: <code>: <message>", the answer of the daemon,
// or "error: client: ..." for a command that sent nothing.
func shellErrorLine(err error) string {
	var ae *apiError

	if errors.As(err, &ae) && ae.Code != "" {
		return "error: " + ae.Code + ": " + ae.Message
	}

	return "error: " + err.Error()
}

// shellHistory is the line history of x/term, kept in a file of mode 0600.
// paused is set while a confirm reads its answer, so the answer is never
// kept.
type shellHistory struct {
	path   string
	lines  []string
	paused bool
}

// shellHistoryPath is NDB_HISTORY (empty turns it off), else ~/.ndb_history.
func shellHistoryPath() string {
	if p, ok := os.LookupEnv("NDB_HISTORY"); ok {
		return p
	}

	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Join(home, ".ndb_history")
}

func openShellHistory() *shellHistory {
	path := shellHistoryPath()

	if path == "" {
		return nil
	}

	h := &shellHistory{path: path}

	if data, err := os.ReadFile(path); err == nil {
		for _, line := range strings.Split(string(data), "\n") {
			if line != "" {
				h.lines = append(h.lines, line)
			}
		}
	}

	h.trim()

	return h
}

func (h *shellHistory) trim() {
	if len(h.lines) > shellHistoryMax {
		h.lines = h.lines[len(h.lines)-shellHistoryMax:]
	}
}

// Add keeps entry, unless a confirm reads it. It writes the file each time.
func (h *shellHistory) Add(entry string) {
	if h.paused || strings.TrimSpace(entry) == "" {
		return
	}

	h.lines = append(h.lines, entry)
	h.trim()

	_ = h.save()
}

func (h *shellHistory) save() error {
	f, err := os.OpenFile(h.path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600)
	if err != nil {
		return err
	}

	defer f.Close()

	if err := f.Chmod(0o600); err != nil {
		return err
	}

	_, err = f.WriteString(strings.Join(h.lines, "\n") + "\n")

	return err
}

// Len and At are the x/term History: At(0) is the newest line.
func (h *shellHistory) Len() int {
	return len(h.lines)
}

func (h *shellHistory) At(idx int) string {
	return h.lines[len(h.lines)-1-idx]
}
