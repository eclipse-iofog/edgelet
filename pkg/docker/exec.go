package docker

import (
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"github.com/eclipse-iofog/edgelet/internal/containerexec"
	"github.com/eclipse-iofog/edgelet/internal/utils/logging"
	"github.com/moby/moby/api/pkg/stdcopy"
	"github.com/moby/moby/client"
)

const (
	execModuleName = "Docker Exec"
	execEndTimeout = 5 * time.Second
)

// CreateExecSession creates an exec session in a container.
// runtimeExecID is ignored — Docker assigns exec ids.
func (c *Client) CreateExecSession(containerID string, _ string, command []string, tty bool) (string, error) {
	logging.LogInfo(execModuleName, fmt.Sprintf("Creating exec session for container: %s, command: %v", containerID, command))

	cli := c.GetClient()
	if cli == nil {
		return "", errors.New("docker client not initialized")
	}

	ctx := c.GetContext()

	inspectResult, err := cli.ContainerInspect(ctx, containerID, client.ContainerInspectOptions{})
	if err != nil {
		logging.LogError(execModuleName, "Error inspecting container for exec env", err)
		return "", fmt.Errorf("failed to inspect container for exec env: %w", err)
	}
	env := inspectResult.Container.Config.Env
	if tty {
		env = containerexec.ExecEnvForTTY(env, "")
	}

	execResp, err := cli.ExecCreate(ctx, containerID, client.ExecCreateOptions{
		Cmd:          command,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		TTY:          tty,
		Env:          env,
	})
	if err != nil {
		logging.LogError(execModuleName, "Error creating exec session", err)
		return "", fmt.Errorf("failed to create exec session: %w", err)
	}

	execID := execResp.ID
	if !tty {
		c.execNoTTY.Store(execID, struct{}{})
	}
	logging.LogInfo(execModuleName, fmt.Sprintf("Exec session created with ID: %s", execID))
	return execID, nil
}

// StartExecSession starts an exec session with I/O handling. It returns when the
// process has ended and its output is copied. With a terminal, the end of stdin
// ends the session too, because it means that the client has left.
func (c *Client) StartExecSession(execID string, stdin io.Reader, stdout, stderr io.Writer) error {
	logging.LogInfo(execModuleName, fmt.Sprintf("Starting exec session: %s", execID))

	cli := c.GetClient()
	if cli == nil {
		return errors.New("docker client not initialized")
	}

	ctx := c.GetContext()

	_, noTTY := c.execNoTTY.LoadAndDelete(execID)
	tty := !noTTY

	execAttachResp, err := cli.ExecAttach(ctx, execID, client.ExecAttachOptions{
		TTY: tty,
	})
	if err != nil {
		logging.LogError(execModuleName, "Error starting exec session", err)
		return fmt.Errorf("failed to start exec session: %w", err)
	}
	defer execAttachResp.Close()
	c.execConns.Store(execID, func() { execAttachResp.Close() })
	defer c.execConns.Delete(execID)

	stdinDone := make(chan struct{})
	if stdin != nil {
		go func() {
			_, err := io.Copy(execAttachResp.Conn, stdin)
			if tty {
				// A failed write means that the process has ended. Its output follows.
				if err == nil {
					close(stdinDone)
				}
				return
			}
			_ = execAttachResp.CloseWrite()
		}()
	}

	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	outputDone := make(chan error, 1)
	go func() {
		var err error
		if tty {
			_, err = io.Copy(stdout, execAttachResp.Reader)
		} else {
			_, err = stdcopy.StdCopy(stdout, stderr, execAttachResp.Reader)
		}
		outputDone <- err
	}()

	select {
	case <-stdinDone:
		return nil
	case err = <-outputDone:
	}
	if err != nil {
		logging.LogError(execModuleName, "Error in exec session I/O", err)
		return err
	}
	c.waitExecEnd(execID)

	logging.LogInfo(execModuleName, fmt.Sprintf("Exec session completed: %s", execID))
	return nil
}

// waitExecEnd waits until the engine has recorded the end of the process. The
// output can end a moment earlier, and there is no exit code before that.
func (c *Client) waitExecEnd(execID string) {
	deadline := time.Now().Add(execEndTimeout)
	for time.Now().Before(deadline) {
		info, err := c.GetExecSessionStatus(execID)
		if err != nil || !info.Running {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// GetExecSessionStatus gets the status of an exec session
func (c *Client) GetExecSessionStatus(execID string) (*client.ExecInspectResult, error) {
	logging.LogDebug(execModuleName, fmt.Sprintf("Getting exec session status: %s", execID))

	cli := c.GetClient()
	if cli == nil {
		return nil, errors.New("docker client not initialized")
	}

	ctx := c.GetContext()

	execInspect, err := cli.ExecInspect(ctx, execID, client.ExecInspectOptions{})
	if err != nil {
		logging.LogError(execModuleName, "Error getting exec session status", err)
		return nil, fmt.Errorf("failed to get exec session status: %w", err)
	}

	return &execInspect, nil
}

// GetExecSessionExitCode returns an exit code only for completed exec sessions.
func (c *Client) GetExecSessionExitCode(execID string) (int, error) {
	info, err := c.GetExecSessionStatus(execID)
	if err != nil {
		return 0, err
	}
	if info.Running {
		return 0, errors.New("exec session is still running")
	}
	return info.ExitCode, nil
}

// ResizeExecSession resizes a running TTY exec session.
func (c *Client) ResizeExecSession(execID string, cols, rows uint32) error {
	cli := c.GetClient()
	if cli == nil {
		return errors.New("docker client not initialized")
	}
	_, err := cli.ExecResize(c.GetContext(), execID, client.ExecResizeOptions{
		Width:  uint(cols),
		Height: uint(rows),
	})
	return err
}

// StopExecSession best-effort stops a Docker exec session. Missing or completed exec is idempotent.
// Docker cannot end the process of an exec, so only the session ends.
func (c *Client) StopExecSession(execID string) error {
	c.execNoTTY.Delete(execID)
	if closeConn, ok := c.execConns.Load(execID); ok {
		if f, ok := closeConn.(func()); ok {
			f()
		}
	}
	info, err := c.GetExecSessionStatus(execID)
	if err != nil {
		if isDockerNotFound(err) {
			return nil
		}
		return err
	}
	if info == nil || !info.Running {
		return nil
	}
	// Docker exec lifecycle is attach-driven; no separate kill API in our client version.
	return nil
}

func isDockerNotFound(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "no such exec") || strings.Contains(msg, "not found")
}
