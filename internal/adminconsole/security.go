package adminconsole

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
)

const (
	actorHeader      = "X-Devtools-Admin-Actor"
	roleHeader       = "X-Devtools-Admin-Role"
	localTokenHeader = "X-Devtools-Local-Token"
	csrfHeader       = "X-Devtools-CSRF"
)

var actorPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._@:+-]{0,127}$`)

type identity struct {
	Actor string `json:"actor"`
	Role  string `json:"role"`
}

type unixConnKey struct{}

// UnixConnContext marks real Unix connections before routing management requests.
func UnixConnContext(ctx context.Context, conn net.Conn) context.Context {
	if _, ok := conn.(*net.UnixConn); ok && conn.LocalAddr().Network() == "unix" {
		return context.WithValue(ctx, unixConnKey{}, true)
	}
	return ctx
}

// ListenUnix binds inside a protected directory and recovers stale sockets.
func ListenUnix(path string) (*net.UnixListener, error) {
	if !filepath.IsAbs(path) || filepath.Clean(path) != path || path == "/" {
		return nil, fmt.Errorf("admin socket path must be a clean absolute path")
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(path))
	if err != nil {
		return nil, fmt.Errorf("resolve admin socket directory: %w", err)
	}
	if err := checkSocketDirectory(parent); err != nil {
		return nil, err
	}
	// The proxy may open the configured path instead of its resolved form.
	// Protect that spelling too so an untrusted user cannot replace an alias.
	if parent != filepath.Dir(path) {
		if err := checkSocketAncestry(filepath.Dir(path)); err != nil {
			return nil, err
		}
	}
	path = filepath.Join(parent, filepath.Base(path))
	// Serialize probe, removal, and bind across concurrent starts in this directory.
	dir, err := os.Open(parent)
	if err != nil {
		return nil, fmt.Errorf("open admin socket directory: %w", err)
	}
	defer dir.Close()
	if err := syscall.Flock(int(dir.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, fmt.Errorf("lock admin socket directory: %w", err)
	}
	addr := &net.UnixAddr{Name: path, Net: "unix"}
	listener, err := net.ListenUnix("unix", addr)
	if errors.Is(err, syscall.EADDRINUSE) {
		if err := removeStaleSocket(path); err != nil {
			return nil, err
		}
		listener, err = net.ListenUnix("unix", addr)
	}
	if err != nil {
		return nil, fmt.Errorf("listen on admin socket: %w", err)
	}
	if err := os.Chmod(path, 0o660); err != nil {
		listener.Close()
		return nil, fmt.Errorf("set admin socket permissions: %w", err)
	}
	return listener, nil
}

func removeStaleSocket(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fmt.Errorf("inspect occupied admin socket path: %w", err)
	}
	if info.Mode()&os.ModeSocket == 0 || info.Sys().(*syscall.Stat_t).Uid != uint32(os.Geteuid()) {
		return errors.New("occupied admin socket path is not a socket owned by the service user")
	}
	conn, err := net.DialTimeout("unix", path, 250*time.Millisecond)
	if err == nil {
		_ = conn.Close()
		return errors.New("admin socket already has an active listener")
	}
	if !errors.Is(err, syscall.ECONNREFUSED) {
		return fmt.Errorf("cannot establish that the admin socket is stale: %w", err)
	}
	current, err := os.Lstat(path)
	if err != nil || !os.SameFile(info, current) {
		return errors.New("admin socket path changed during recovery")
	}
	if err := os.Remove(path); err != nil {
		return fmt.Errorf("remove stale admin socket: %w", err)
	}
	return nil
}

func checkSocketDirectory(parent string) error {
	uid := uint32(os.Geteuid())
	for dir := parent; ; dir = filepath.Dir(dir) {
		info, err := os.Stat(dir)
		if err != nil {
			return fmt.Errorf("inspect admin socket directory: %w", err)
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		mode := info.Mode()
		if !mode.IsDir() || (owner != uid && owner != 0) {
			return fmt.Errorf("admin socket directory ancestry must be owned by the service user or root")
		}
		if dir == parent && (owner != uid || mode.Perm()&0o027 != 0) {
			return fmt.Errorf("admin socket directory must be owned by the service user and grant at most group read/execute")
		}
		if mode.Perm()&0o022 != 0 && mode&os.ModeSticky == 0 {
			return fmt.Errorf("admin socket directory ancestry cannot be replaceable by other users")
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func checkSocketAncestry(parent string) error {
	uid := uint32(os.Geteuid())
	for dir := parent; ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err != nil {
			return fmt.Errorf("inspect admin socket path: %w", err)
		}
		owner := info.Sys().(*syscall.Stat_t).Uid
		if (owner != uid && owner != 0) || (info.IsDir() && info.Mode().Perm()&0o022 != 0 && info.Mode()&os.ModeSticky == 0) {
			return fmt.Errorf("admin socket path aliases cannot be replaceable by other users")
		}
		if filepath.Dir(dir) == dir {
			return nil
		}
	}
}

func checkOrigin(origin string, local bool) error {
	u, err := url.Parse(origin)
	if err != nil || u.Hostname() == "" || u.User != nil || u.RawQuery != "" || u.ForceQuery ||
		u.Fragment != "" || u.Path != "" || origin != u.Scheme+"://"+u.Host {
		return fmt.Errorf("admin origin must be an exact scheme and host with optional port")
	}
	if local {
		if (u.Scheme == "http" || u.Scheme == "https") &&
			(u.Hostname() == "localhost" || net.ParseIP(u.Hostname()).IsLoopback()) {
			return nil
		}
		return fmt.Errorf("local admin fixture requires a loopback origin")
	}
	if u.Scheme == "https" {
		return nil
	}
	return fmt.Errorf("admin origin requires HTTPS")
}

// authenticate consumes identity asserted by the authenticated proxy on the
// protected socket. Local mode uses a separate fixture secret and fixed identity.
func (h *Handler) authenticate(r *http.Request) (identity, int) {
	if len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("Proxy-Authorization")) != 0 {
		return identity{}, http.StatusUnauthorized
	}
	actor, role := singleHeader(r, actorHeader), singleHeader(r, roleHeader)
	localToken := singleHeader(r, localTokenHeader)
	if h.opts.LocalToken != "" {
		if len(r.Header.Values(actorHeader)) != 0 || len(r.Header.Values(roleHeader)) != 0 ||
			subtle.ConstantTimeCompare([]byte(localToken), []byte(h.opts.LocalToken)) != 1 {
			return identity{}, http.StatusUnauthorized
		}
		return identity{Actor: "local-test-admin", Role: "admin"}, 0
	}
	if len(r.Header.Values(localTokenHeader)) != 0 || !actorPattern.MatchString(actor) {
		return identity{}, http.StatusUnauthorized
	}
	if role != "viewer" && role != "admin" {
		return identity{}, http.StatusForbidden
	}
	return identity{Actor: actor, Role: role}, 0
}

func singleHeader(r *http.Request, name string) string {
	values := r.Header.Values(name)
	if len(values) != 1 {
		return ""
	}
	return values[0]
}

func (h *Handler) csrfToken(user identity) string {
	mac := hmac.New(sha256.New, h.csrfSecret[:])
	mac.Write([]byte(user.Role + "\x00" + user.Actor))
	return hex.EncodeToString(mac.Sum(nil))
}

func (h *Handler) validWrite(r *http.Request, user identity) bool {
	return user.Role == "admin" && singleHeader(r, "Origin") == h.opts.Origin &&
		!strings.EqualFold(r.Header.Get("Sec-Fetch-Site"), "cross-site") &&
		hmac.Equal([]byte(singleHeader(r, csrfHeader)), []byte(h.csrfToken(user)))
}
