package pat

import (
	"errors"
	"net"
	"os"
	"time"
)

// systemd sends the socket path in NOTIFY_SOCKET. An abstract socket is prefixed
// with '@' on the wire but uses a NUL byte in the address.
const notifySocketEnv = "NOTIFY_SOCKET"

// NotifySystemd sends a single sd_notify(3) message to the service manager.
//
// It is used to put the PAT diagnosis on the Status= line that
// "systemctl status" prints, and to signal readiness for Type=notify.
//
// A message is a NUL-separated sequence of "KEY=value" assignments. When
// NOTIFY_SOCKET is unset (the program was started by hand or by systemd-run
// without notify support) the call is a no-op so callers need no branching.
func NotifySystemd(state ...string) error {
	socket := os.Getenv(notifySocketEnv)
	if socket == "" {
		return nil
	}
	if len(state) == 0 {
		return nil
	}

	addr := socket
	if addr[0] == '@' {
		// Abstract namespace: the leading '@' stands for a NUL byte.
		addr = "\x00" + addr[1:]
	}
	conn, err := net.DialTimeout("unixgram", addr, 2*time.Second)
	if err != nil {
		return errors.New("cannot reach the service manager")
	}
	defer conn.Close()

	payload := ""
	for i, s := range state {
		if i > 0 {
			payload += "\n"
		}
		payload += s
	}
	if err := conn.SetWriteDeadline(time.Now().Add(2 * time.Second)); err != nil {
		return errors.New("cannot set notify deadline")
	}
	if _, err := conn.Write([]byte(payload)); err != nil {
		return errors.New("cannot send a notification")
	}
	return nil
}

// StatusText builds the payload that makes "systemctl status" show the PAT
// state and the action needed. Every value is capped so the line stays
// readable.
func StatusText(ds []Diagnosis) string {
	return "STATUS=" + StatusLine(ds)
}
