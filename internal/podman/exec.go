package podman

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"time"
)

const execAPIURL = "http://podman/v4.8.0/libpod"
const execCleanupTimeout = 5 * time.Second

type execAPI struct {
	dial   execDial
	client *http.Client
}

type execSession struct {
	ID, ContainerID string
	Running         *bool
	CanRemove       bool
	ExitCode        *int
}

// ExecService runs an attached exec session only after verifying that Podman
// associated it with the previously verified Service container.
func (cli CLI) ExecService(ctx context.Context, target ContainerInspection, argv []string, stdin io.Reader, stdout, stderr io.Writer) (int, error) {
	if !fullID.MatchString(target.ID) {
		return 0, errors.New("could not verify full Service container ID")
	}
	api, closeAPI, err := cli.openExecAPI(ctx)
	if err != nil {
		return 0, err
	}
	defer closeAPI()
	return api.run(ctx, target.ID, argv, stdin, stdout, stderr)
}

func (api execAPI) run(ctx context.Context, containerID string, argv []string, stdin io.Reader, stdout, stderr io.Writer) (code int, err error) {
	terminal := execTerminalFor(stdin, stdout)
	sessionID, err := api.createSession(ctx, containerID, argv, terminal != nil)
	if err != nil {
		return 0, err
	}
	path := "/exec/" + sessionID
	defer func() {
		if cleanupErr := api.remove(context.WithoutCancel(ctx), path); cleanupErr != nil {
			err = errors.Join(err, fmt.Errorf("clean up exec session: %w", cleanupErr))
		}
	}()

	session, err := api.inspect(ctx, sessionID, containerID)
	if err != nil {
		return 0, err
	}
	if *session.Running {
		return 0, errors.New("new exec session is already running")
	}
	if err := api.attach(ctx, path, terminal, stdin, stdout, stderr); err != nil {
		return 0, fmt.Errorf("attach to exec session: %w", err)
	}
	session, err = api.inspect(ctx, sessionID, containerID)
	if err != nil {
		return 0, err
	}
	// Podman reports CanRemove only once the session has stopped. A
	// never-started session also has Running=false and a zero exit code.
	if !session.CanRemove || *session.Running || session.ExitCode == nil || *session.ExitCode < 0 || *session.ExitCode > 255 {
		return 0, errors.New("could not verify exec session exit status")
	}
	return *session.ExitCode, nil
}

func (api execAPI) createSession(ctx context.Context, containerID string, argv []string, tty bool) (string, error) {
	create := struct {
		Cmd                                     []string
		AttachStdin, AttachStdout, AttachStderr bool
		Tty                                     bool
	}{
		Cmd:          argv,
		AttachStdin:  true,
		AttachStdout: true,
		AttachStderr: true,
		Tty:          tty,
	}
	var created struct{ ID string }
	status, err := api.request(ctx, http.MethodPost, "/containers/"+containerID+"/exec", create, &created, http.StatusCreated)
	if err != nil {
		switch status {
		case http.StatusNotFound, http.StatusConflict:
			return "", fmt.Errorf("verified Service is unavailable: %w", err)
		case 0, http.StatusCreated:
			return "", fmt.Errorf("create exec session (if the response was lost, a session may remain): %w", err)
		default:
			return "", fmt.Errorf("create exec session: %w", err)
		}
	}
	if !fullID.MatchString(created.ID) {
		return "", errors.New("Podman did not report a valid exec session ID; a session may remain")
	}
	return created.ID, nil
}

func (api execAPI) inspect(ctx context.Context, sessionID, containerID string) (execSession, error) {
	var session execSession
	status, err := api.request(ctx, http.MethodGet, "/exec/"+sessionID+"/json", nil, &session, http.StatusOK)
	if err != nil {
		if status == http.StatusNotFound {
			return execSession{}, fmt.Errorf("verified Service or exec session is unavailable: %w", err)
		}
		return execSession{}, fmt.Errorf("inspect exec session: %w", err)
	}
	if session.ID != sessionID || session.ContainerID != containerID || session.Running == nil {
		return execSession{}, errors.New("could not verify that exec session belongs to the selected Service container")
	}
	return session, nil
}

func (api execAPI) remove(ctx context.Context, path string) error {
	// Keep the total cleanup time bounded even if absence needs a second check.
	ctx, cancel := context.WithTimeout(ctx, execCleanupTimeout)
	defer cancel()
	status, err := api.request(ctx, http.MethodPost, path+"/remove", struct{ Force bool }{true}, nil, http.StatusOK)
	if status == http.StatusNotFound {
		// A 404 can refer to either the session or the endpoint itself.
		if inspectStatus, _ := api.request(ctx, http.MethodGet, path+"/json", nil, nil, http.StatusOK); inspectStatus == http.StatusNotFound {
			return nil
		}
	}
	return err
}

func execRequest(ctx context.Context, method, path string, body any) (*http.Request, error) {
	var data []byte
	if body != nil {
		var err error
		data, err = json.Marshal(body)
		if err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, method, execAPIURL+path, bytes.NewReader(data))
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	return req, nil
}

func (api execAPI) request(ctx context.Context, method, path string, body, result any, wantStatus int) (int, error) {
	ctx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	req, err := execRequest(ctx, method, path, body)
	if err != nil {
		return 0, err
	}
	resp, err := api.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	// Backend diagnostics can echo configured command arguments or environment.
	if resp.StatusCode != wantStatus {
		return resp.StatusCode, execHTTPError(resp.StatusCode)
	}
	if result == nil {
		return resp.StatusCode, nil
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return resp.StatusCode, err
	}
	if err := json.Unmarshal(data, result); err != nil {
		return resp.StatusCode, errors.New("invalid Podman API response")
	}
	return resp.StatusCode, nil
}

func execHTTPError(status int) error {
	return fmt.Errorf("Podman API returned HTTP %d (%s)", status, http.StatusText(status))
}

func (api execAPI) attach(ctx context.Context, path string, terminal *execTerminal, stdin io.Reader, stdout, stderr io.Writer) (err error) {
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	start := struct {
		Detach, Tty bool
		Height      uint16 `json:"h"`
		Width       uint16 `json:"w"`
	}{Tty: terminal != nil}
	if terminal != nil {
		restore, err := terminal.raw()
		if err != nil {
			return fmt.Errorf("configure terminal: %w", err)
		}
		defer restore()
		start.Width, start.Height = terminal.size()
	}
	req, err := execRequest(ctx, http.MethodPost, path+"/start", start)
	if err != nil {
		return err
	}
	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", "tcp")

	// Retain the socket for a half-close at stdin EOF and the buffered
	// reader for bytes already read past the upgrade response.
	setupCtx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	conn, err := api.dial(setupCtx)
	if err != nil {
		return err
	}
	defer conn.Close()
	stopSetup := context.AfterFunc(setupCtx, func() { _ = conn.Close() })
	defer stopSetup()
	reader, err := upgradeExec(setupCtx, conn, req)
	if err != nil {
		return err
	}
	if !stopSetup() {
		return setupCtx.Err()
	}
	cancel()
	stop := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stop()

	inputCtx, stopInput := context.WithCancel(ctx)
	input, waitForInput := execInput(inputCtx, stdin)
	inputDone := make(chan struct{})
	defer func() {
		stopInput()
		_ = conn.Close()
		if waitForInput {
			<-inputDone
		}
	}()
	go func() {
		defer close(inputDone)
		// A command can exit while stdin is still open or being written.
		_, _ = io.Copy(conn, input)
		_ = conn.CloseWrite()
	}()
	return copyExecOutput(reader, terminal != nil, stdout, stderr)
}

func upgradeExec(ctx context.Context, conn execConn, req *http.Request) (_ *bufio.Reader, err error) {
	defer func() {
		if ctx.Err() != nil {
			err = ctx.Err()
		}
	}()
	if err := req.Write(conn); err != nil {
		return nil, err
	}
	reader := bufio.NewReader(conn)
	resp, err := http.ReadResponse(reader, req)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusSwitchingProtocols {
		if resp.StatusCode == http.StatusNotFound || resp.StatusCode == http.StatusConflict {
			return nil, fmt.Errorf("verified Service or exec session is unavailable: %w", execHTTPError(resp.StatusCode))
		}
		return nil, execHTTPError(resp.StatusCode)
	}
	return reader, nil
}

func copyExecOutput(reader io.Reader, tty bool, stdout, stderr io.Writer) error {
	if tty {
		_, err := io.Copy(stdout, reader)
		return err
	}
	var header [8]byte
	for {
		if _, err := io.ReadFull(reader, header[:]); err != nil {
			if err == io.EOF {
				return nil
			}
			return err
		}
		var out io.Writer
		switch header[0] {
		case 0, 1:
			out = stdout
		case 2:
			out = stderr
		case 3:
			return errors.New("Podman reported an exec stream error")
		default:
			return errors.New("invalid Podman exec stream frame")
		}
		if _, err := io.CopyN(out, reader, int64(binary.BigEndian.Uint32(header[4:]))); err != nil {
			return fmt.Errorf("stream exec output: %w", err)
		}
	}
}
