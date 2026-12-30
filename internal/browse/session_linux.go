package browse

import (
	"cmp"
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"
)

const (
	workPrefix   = "virtkeep-browse-"
	queryTimeout = 2 * time.Second
	closeTimeout = time.Minute
)

var (
	// ErrNoAnswer reports a session that is stopped or stuck. The answers of the others are still valid.
	ErrNoAnswer = errors.New("a session does not answer")

	errNotMounted = errors.New("no active virtkeep session on this directory")
	errNotClosed  = errors.New("the session did not confirm the unmount")
)

// Session describes a visible, read-only mount. No repository credentials cross the socket.
type Session struct {
	Until     time.Time `json:"until"`
	Machine   string    `json:"machine"`
	Snapshot  string    `json:"snapshot"`
	Directory string    `json:"directory"`
	Raw       bool      `json:"raw"`
}

// control serves one session under its existing private working directory. Only the process
// that opened the mount can close it. The client never invokes umount on a supplied path.
type control struct {
	work    *os.File
	closing net.Conn
	done    chan struct{}
	err     error
}

// A service and a shell can see the same tmp directory but different mounts at the same path.
func controlName() (string, error) {
	namespace, err := os.Readlink("/proc/self/ns/mnt")
	if err != nil {
		return "", fmt.Errorf("identify the mount namespace: %w", err)
	}

	return "session-" + namespace, nil
}

// A Linux socket address can only hold 107 path bytes. A descriptor keeps the path
// short even with a long TMPDIR and pins the directory until the socket is removed.
func controlAddress(directory *os.File, name string) string {
	return fmt.Sprintf("/proc/self/fd/%d/%s", directory.Fd(), name)
}

func openWork(path string) (*os.File, error) {
	root, err := os.OpenRoot(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("open the temporary directory: %w", err)
	}

	defer discard(root)

	directory, err := root.OpenFile(filepath.Base(path), os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return nil, fmt.Errorf("open the session directory: %w", err)
	}

	return directory, nil
}

func (c *control) close(listener *net.UnixListener) error {
	return errors.Join(listener.Close(), c.work.Close())
}

func (c *control) listen(work string, session Session) (*net.UnixListener, error) {
	name, err := controlName()
	if err != nil {
		return nil, err
	}

	c.work, err = openWork(work)
	if err != nil {
		return nil, err
	}

	address := &net.UnixAddr{Name: controlAddress(c.work, name), Net: "unix"}

	listener, err := net.ListenUnix("unix", address)
	if err != nil {
		return nil, fmt.Errorf("open the session socket: %w", errors.Join(err, c.work.Close()))
	}

	c.done = make(chan struct{})
	go c.serve(listener, session)

	return listener, nil
}

func (c *control) serve(listener *net.UnixListener, session Session) {
	defer close(c.done)

	for {
		client, err := listener.AcceptUnix()
		if err != nil {
			if !errors.Is(err, net.ErrClosed) {
				c.err = fmt.Errorf("accept a session query: %w", err)
			}

			return
		}

		if wantsClose(client, session) {
			c.closing = client

			return
		}

		discard(client)
	}
}

// A listing ends with the client closing its end. Only a client that has matched the
// directory on this very connection asks for shutdown and waits for confirmation.
func wantsClose(client net.Conn, session Session) bool {
	err := client.SetDeadline(time.Now().Add(queryTimeout))
	if err != nil {
		return false
	}

	err = json.MarshalEncode(jsontext.NewEncoder(client), session)
	if err != nil {
		return false
	}

	var request [1]byte

	_, err = io.ReadFull(client, request[:])

	return err == nil && request[0] == 'u'
}

func (c *control) confirm(result error) {
	if c.closing == nil {
		return
	}

	defer discard(c.closing)

	if result == nil && c.closing.SetWriteDeadline(time.Now().Add(queryTimeout)) == nil {
		_, err := c.closing.Write([]byte{'y'})
		if err != nil {
			slog.Debug("confirming the unmount failed", "error", err)
		}
	}
}

func discard(client io.Closer) {
	// A disconnected client must not make a working mount fail.
	err := client.Close()
	if err != nil {
		slog.Debug("closing the session connection failed", "error", err)
	}
}

// Sessions lists this user's active mounts, even if the repository has become inaccessible. With ErrNoAnswer, the list
// has the ones that did answer.
func Sessions(ctx context.Context) ([]Session, error) {
	return visitSessions(ctx, "")
}

// Unmount asks the session serving directory to release all layers and the repository lock.
func Unmount(ctx context.Context, directory string) error {
	absolute, err := filepath.Abs(directory)
	if err != nil {
		return fmt.Errorf("locate the directory: %w", err)
	}

	target, err := filepath.EvalSymlinks(absolute)
	if err != nil {
		return fmt.Errorf("find the directory: %w", err)
	}

	_, err = visitSessions(ctx, target)

	return err
}

func visitSessions(ctx context.Context, target string) ([]Session, error) {
	name, err := controlName()
	if err != nil {
		return nil, err
	}

	directories, err := workDirectories()
	if err != nil {
		return nil, err
	}

	var (
		result []Session
		silent error
	)

	for _, directory := range directories {
		session, err := query(ctx, directory, name, target)
		// Other sessions can be starting, stopping or left behind by a crash.
		if stale(err) {
			continue
		}

		// A stopped process keeps its socket. It must not hide the other sessions.
		if errors.Is(err, os.ErrDeadlineExceeded) && !errors.Is(err, errNotClosed) {
			silent = errors.Join(silent, fmt.Errorf("%w: %s", ErrNoAnswer, directory))

			continue
		}

		if err != nil {
			return nil, fmt.Errorf("query the session: %w", err)
		}

		if session.Directory == "" {
			continue
		}

		if target == session.Directory {
			return nil, nil
		}

		result = append(result, session)
	}

	if target != "" {
		return nil, errors.Join(fmt.Errorf("%w: %s", errNotMounted, target), silent)
	}

	slices.SortFunc(result, func(left, right Session) int { return cmp.Compare(left.Directory, right.Directory) })

	return result, silent
}

// workDirectories also returns the ones that belong to other users, because names prove nothing.
func workDirectories() ([]string, error) {
	parent := os.TempDir()

	entries, err := os.ReadDir(parent)
	if err != nil {
		return nil, fmt.Errorf("find session sockets: %w", err)
	}

	var directories []string

	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), workPrefix) && entry.IsDir() {
			directories = append(directories, filepath.Join(parent, entry.Name()))
		}
	}

	return directories, nil
}

func stale(err error) bool {
	return !errors.Is(err, errNotClosed) && (errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ECONNREFUSED) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, io.EOF))
}

func owned(directory *os.File) bool {
	info, err := directory.Stat()
	if err != nil || !info.IsDir() || info.Mode().Perm()&0o077 != 0 {
		return false
	}

	stat, ok := info.Sys().(*syscall.Stat_t)

	return ok && int(stat.Uid) == os.Geteuid()
}

func query(ctx context.Context, path, name, target string) (Session, error) {
	directory, err := openWork(path)
	if err != nil {
		if errors.Is(err, os.ErrPermission) {
			return Session{}, nil
		}

		return Session{}, err
	}

	defer discard(directory)

	if !owned(directory) {
		return Session{}, nil
	}

	return exchange(ctx, controlAddress(directory, name), target)
}

func exchange(ctx context.Context, address, target string) (Session, error) {
	var dialer net.Dialer

	dialer.Timeout = queryTimeout

	client, err := dialer.DialContext(ctx, "unix", address)
	if err != nil {
		return Session{}, fmt.Errorf("connect: %w", err)
	}

	defer discard(client)

	err = client.SetDeadline(time.Now().Add(queryTimeout))
	if err != nil {
		return Session{}, fmt.Errorf("limit the query: %w", err)
	}

	var session Session

	const maxReply = 64 << 10

	err = json.UnmarshalDecode(jsontext.NewDecoder(io.LimitReader(client, maxReply)), &session)
	if err != nil {
		return Session{}, fmt.Errorf("read the mount: %w", err)
	}

	if target != "" && session.Directory == target {
		return session, requestClose(ctx, client)
	}

	return session, nil
}

func requestClose(ctx context.Context, client net.Conn) error {
	err := client.SetDeadline(time.Now().Add(closeTimeout))
	if err != nil {
		return fmt.Errorf("limit the wait: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { discard(client) })
	defer stop()

	_, err = client.Write([]byte{'u'})
	if err != nil {
		return fmt.Errorf("request unmount: %w", err)
	}

	var reply [1]byte

	_, err = io.ReadFull(client, reply[:])
	if err != nil || reply[0] != 'y' {
		return errors.Join(errNotClosed, ctx.Err(), err)
	}

	return nil
}
