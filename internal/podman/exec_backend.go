package podman

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

type execConn interface {
	net.Conn
	CloseWrite() error
}

type execDial func(context.Context) (execConn, error)

func (cli CLI) openExecAPI(ctx context.Context) (execAPI, func(), error) {
	var backend mutationBackend
	if err := cli.readMutationJSON(ctx, &backend, "inspect selected backend", "info", "--format", "json"); err != nil {
		return execAPI{}, nil, err
	}
	if backend.Host.ServiceIsRemote == nil || backend.Host.Security.Rootless == nil ||
		backend.Host.Hostname == "" || backend.Store.GraphRoot == "" || backend.Store.RunRoot == "" {
		return execAPI{}, nil, errors.New("could not verify the selected Podman backend and store")
	}
	if *backend.Host.ServiceIsRemote {
		machine, err := cli.selectedMachine(ctx, backend)
		if err != nil {
			return execAPI{}, nil, err
		}
		return verifyExecAPI(ctx, cli.machineExecDial(machine, backend), backend)
	}
	if runtime.GOOS != "linux" || !*backend.Host.Security.Rootless || os.Geteuid() <= 0 {
		return execAPI{}, nil, errors.New("Service exec requires local rootless Linux Podman or a verified Podman machine")
	}

	socket := strings.TrimPrefix(backend.Host.RemoteSocket.Path, "unix://")
	if filepath.IsAbs(socket) && isOwnedExecSocket(socket) {
		api, closeAPI, err := verifyExecAPI(ctx, unixExecDial(socket), backend)
		if err == nil {
			return api, closeAPI, nil
		}
	}
	if err := ctx.Err(); err != nil {
		return execAPI{}, nil, err
	}
	return cli.openPrivateExecAPI(ctx, backend)
}

func verifyExecAPI(ctx context.Context, dial execDial, want mutationBackend) (execAPI, func(), error) {
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dial(ctx)
		},
	}
	api := execAPI{dial: dial, client: &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}}
	var got struct {
		mutationBackend
		Version struct{ APIVersion string }
	}
	_, err := api.request(ctx, http.MethodGet, "/info", nil, &got, http.StatusOK)
	if err != nil {
		transport.CloseIdleConnections()
		return execAPI{}, nil, fmt.Errorf("verify Podman API socket: %w", err)
	}
	if got.Host.Hostname != want.Host.Hostname || got.Store != want.Store ||
		got.Host.Security.Rootless == nil || *got.Host.Security.Rootless != *want.Host.Security.Rootless {
		transport.CloseIdleConnections()
		return execAPI{}, nil, errors.New("Podman API socket did not match the selected store")
	}
	if !supportsExecRemoval(got.Version.APIVersion) {
		transport.CloseIdleConnections()
		return execAPI{}, nil, errors.New("Service exec requires Podman API 4.8 or later for exec session cleanup")
	}
	return api, transport.CloseIdleConnections, nil
}

func supportsExecRemoval(version string) bool {
	parts := strings.SplitN(version, ".", 3)
	if len(parts) < 2 {
		return false
	}
	major, majorErr := strconv.Atoi(parts[0])
	minor, minorErr := strconv.Atoi(parts[1])
	return majorErr == nil && minorErr == nil && (major > 4 || major == 4 && minor >= 8)
}

func unixExecDial(socket string) execDial {
	return func(ctx context.Context) (execConn, error) {
		conn, err := (&net.Dialer{}).DialContext(ctx, "unix", socket)
		if err != nil {
			return nil, err
		}
		return conn.(*net.UnixConn), nil
	}
}

func (cli CLI) openPrivateExecAPI(ctx context.Context, backend mutationBackend) (execAPI, func(), error) {
	dir, err := os.MkdirTemp("", "apc-exec-")
	if err != nil {
		return execAPI{}, nil, fmt.Errorf("create private Podman API directory: %w", err)
	}
	socket := filepath.Join(dir, "api.sock")
	processCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
	cmd := cli.newCommand(processCtx, "--remote=false", "system", "service", "--time=0", "unix://"+socket)
	if err := cmd.Start(); err != nil {
		stop()
		_ = os.RemoveAll(dir)
		return execAPI{}, nil, fmt.Errorf("start private Podman API service: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = cmd.Wait()
	}()
	closeProcess := func() {
		stop()
		<-done
		_ = os.RemoveAll(dir)
	}

	startupCtx, cancel := context.WithTimeout(ctx, inspectionTimeout)
	defer cancel()
	if err := waitForExecSocket(startupCtx, socket, done); err != nil {
		closeProcess()
		return execAPI{}, nil, err
	}
	api, closeAPI, err := verifyExecAPI(startupCtx, unixExecDial(socket), backend)
	if err != nil {
		closeProcess()
		return execAPI{}, nil, err
	}
	return api, func() {
		closeAPI()
		closeProcess()
	}, nil
}

func waitForExecSocket(ctx context.Context, socket string, done <-chan struct{}) error {
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()
	for {
		if isOwnedExecSocket(socket) {
			conn, err := unixExecDial(socket)(ctx)
			if err == nil {
				_ = conn.Close()
				return nil
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("wait for private Podman API socket: %w", ctx.Err())
		case <-done:
			return errors.New("private Podman API service exited before opening its socket")
		case <-ticker.C:
		}
	}
}
