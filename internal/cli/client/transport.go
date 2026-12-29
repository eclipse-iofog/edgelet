package client

import (
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/cli/output"
	"github.com/gorilla/websocket"
	"golang.org/x/term"
)

// StdinIsTerminal reports whether the command runs with a terminal on stdin.
func StdinIsTerminal() bool {
	return term.IsTerminal(int(os.Stdin.Fd()))
}

// AttachExecSession attaches to an exec WebSocket session and streams stdin/stdout/stderr.
// tty says whether the session was created with a terminal.
// Returns the remote command exit code when the session ends cleanly.
func AttachExecSession(c *Client, selector, sessionID string, tty bool) (int, error) {
	conn, err := DialWS(c, "/v1/ms/"+selector+"/exec/sessions/"+sessionID+":attach")
	if err != nil {
		return 0, fmt.Errorf("attach exec session: %w", err)
	}
	defer conn.Close()

	if tty {
		if oldState, rawErr := term.MakeRaw(int(os.Stdin.Fd())); rawErr == nil {
			defer func() {
				_ = term.Restore(int(os.Stdin.Fd()), oldState)
			}()
		}
	}
	return streamExec(conn, tty, os.Stdin, os.Stdout, os.Stderr)
}

// streamExec copies the streams of an exec session until the server reports its
// end. The end of stdin does not end the session: a command in a script often has
// no input, and its output and exit code arrive later.
func streamExec(conn *websocket.Conn, tty bool, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	var writeMu sync.Mutex
	if tty {
		sendResize := func() {
			cols, rows, err := terminalSize()
			if err != nil {
				return
			}
			writeMu.Lock()
			defer writeMu.Unlock()
			_ = conn.WriteJSON(map[string]any{
				"type": "resize",
				"cols": cols,
				"rows": rows,
			})
		}
		sendResize()
		stopResize := watchExecResize(sendResize)
		defer stopResize()
	}
	go func() {
		buf := make([]byte, 1024)
		for {
			n, readErr := stdin.Read(buf)
			writeMu.Lock()
			if n > 0 {
				_ = conn.WriteMessage(websocket.BinaryMessage, buf[:n])
			}
			if readErr != nil {
				if tty {
					// The terminal is gone.
					_ = conn.WriteMessage(websocket.CloseMessage, websocket.FormatCloseMessage(websocket.CloseNormalClosure, ""))
				} else {
					_ = conn.WriteJSON(map[string]any{"type": "closeStdin"})
				}
			}
			writeMu.Unlock()
			if readErr != nil {
				return
			}
		}
	}()

	for {
		var event map[string]any
		if err := conn.ReadJSON(&event); err != nil {
			return 0, fmt.Errorf("the connection to Edgelet ended before the command did: %w", err)
		}
		line := output.MapValueAsRawString(event, "line")
		switch output.MapValueAsString(event, "stream") {
		case "stderr":
			_, _ = io.WriteString(stderr, line)
		case "stdout":
			_, _ = io.WriteString(stdout, line)
		case "control":
			if message, ok := event["error"].(string); ok && message != "" {
				return 0, errors.New(message)
			}
			return execExitCode(event["exitCode"])
		}
	}
}

func execExitCode(raw any) (int, error) {
	switch typed := raw.(type) {
	case float64:
		return int(typed), nil
	case string:
		if parsed, err := strconv.Atoi(strings.TrimSpace(typed)); err == nil {
			return parsed, nil
		}
	}
	return 0, errors.New("no exit code for the command from Edgelet")
}

// StreamMSLogs follows microservice logs over WebSocket.
func StreamMSLogs(c *Client, id, tail, since, until string, timestamps bool) error {
	wsPath := "/v1/ms/" + id + "/logs:stream?tail=" + url.QueryEscape(tail)
	if since != "" {
		wsPath += "&since=" + url.QueryEscape(since)
	}
	if until != "" {
		wsPath += "&until=" + url.QueryEscape(until)
	}
	return streamLogs(c, wsPath, timestamps)
}

// StreamSystemLogs follows daemon logs over WebSocket.
func StreamSystemLogs(c *Client, tail, since, until string, timestamps bool) error {
	wsPath := "/v1/system/logs:stream?tailLines=" + url.QueryEscape(tail)
	if since != "" {
		wsPath += "&since=" + url.QueryEscape(since)
	}
	if until != "" {
		wsPath += "&until=" + url.QueryEscape(until)
	}
	return streamLogs(c, wsPath, timestamps)
}

func streamLogs(c *Client, wsPath string, timestamps bool) error {
	conn, err := DialWS(c, wsPath)
	if err != nil {
		return fmt.Errorf("stream logs: %w", err)
	}
	defer conn.Close()
	for {
		var event map[string]any
		if err := conn.ReadJSON(&event); err != nil {
			if websocket.IsCloseError(err, websocket.CloseNormalClosure, websocket.CloseGoingAway) {
				return nil
			}
			return nil
		}
		line := output.MapValueAsRawString(event, "line")
		output.WriteStreamLogLine(os.Stdout, output.MapValueAsString(event, "ts"), line, timestamps)
	}
}

// DialWS opens a EdgeletAPI WebSocket using the same auth/dial behavior as the legacy CLI.
func DialWS(c *Client, path string) (*websocket.Conn, error) {
	wsURL := "wss://localhost:54321" + path
	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: true, // #nosec G402 local daemon endpoint
		},
	}
	header := map[string][]string{"Authorization": {"Bearer " + strings.TrimSpace(c.Token())}}
	conn, _, err := dialer.Dial(wsURL, header)
	if err != nil {
		return nil, err
	}
	return conn, nil
}

func terminalSize() (uint32, uint32, error) {
	ws, err := os.Stdout.Stat()
	if err != nil {
		return 0, 0, err
	}
	if (ws.Mode() & os.ModeCharDevice) == 0 {
		return 0, 0, errors.New("stdout is not terminal")
	}
	cols, rows, err := term.GetSize(int(os.Stdout.Fd()))
	if err != nil {
		return 0, 0, err
	}
	return uint32(cols), uint32(rows), nil // #nosec G115 -- terminal dimensions from term.GetSize are small positive ints
}
