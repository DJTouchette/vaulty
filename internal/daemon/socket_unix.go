//go:build !windows

package daemon

import (
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"syscall"
	"time"
)

// StartSocketListener creates a Unix domain socket listener and starts
// serving HTTP on it. Returns the listener and server for cleanup.
func StartSocketListener(socketPath string, handler http.Handler) (net.Listener, *http.Server, error) {
	if conn, err := net.DialTimeout("unix", socketPath, time.Second); err == nil {
		conn.Close()
		return nil, nil, fmt.Errorf("another daemon is already listening there")
	}
	os.Remove(socketPath) // clean up stale socket

	// Create the socket private, rather than tightening it once it is reachable.
	old := syscall.Umask(0177)
	ln, err := net.Listen("unix", socketPath)
	syscall.Umask(old)
	if err != nil {
		return nil, nil, err
	}

	server := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Printf("Listening on %s", socketPath)
		if err := server.Serve(ln); err != nil && err != http.ErrServerClosed {
			log.Printf("Socket server error: %v", err)
		}
	}()

	return ln, server, nil
}

// ownSocket reports whether the socket belongs to this user. In a shared
// directory such as /tmp another user could be listening in the daemon's place.
func ownSocket(path string) bool {
	info, err := os.Stat(path)
	if err != nil {
		return false
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	return ok && int(st.Uid) == os.Getuid()
}
