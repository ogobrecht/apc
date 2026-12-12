package podman

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"
)

func (cli CLI) machineExecDial(machine selectedMachine, backend mutationBackend) execDial {
	store := fmt.Sprintf(storeFields, backend.Host.Hostname, backend.Store.GraphRoot, backend.Store.RunRoot, *backend.Host.Security.Rootless)
	guestCmd := guestShellCommand("sh", "-c", execGuestSocket, "apc", machine.user, machine.uid, store, storeFormat, machine.socket)
	return func(ctx context.Context) (execConn, error) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		// The lifetime of the connection is managed by its caller. The dial
		// context only governs opening it, including for HTTP keep-alive.
		childCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
		cmd := cli.newCommand(childCtx, "machine", "ssh", "--username", machine.user, "--", machine.name, guestCmd)
		reader, stdin, err := os.Pipe()
		if err != nil {
			stop()
			return nil, err
		}
		// Own the read end so cmd.Wait cannot close it before the client
		// consumes the final response bytes from the SSH process.
		stdout, writer, err := os.Pipe()
		if err != nil {
			stop()
			_ = reader.Close()
			_ = stdin.Close()
			return nil, err
		}
		cmd.Stdin = reader
		cmd.Stdout = writer
		err = cmd.Start()
		_ = reader.Close()
		_ = writer.Close()
		if err != nil {
			stop()
			_ = stdin.Close()
			_ = stdout.Close()
			return nil, fmt.Errorf("open Podman machine API connection: %w", err)
		}

		done := make(chan struct{})
		go func() {
			defer close(done)
			_ = cmd.Wait()
		}()
		return &execSSHConn{
			reader: stdout, writer: stdin, closeProcess: sync.OnceFunc(func() {
				_ = stdin.Close()
				_ = stdout.Close()
				stop()
				<-done
			}),
		}, nil
	}
}

// Use Podman's own raw socket relay inside the SSH session. Recheck the
// account and store for each connection, including the dedicated attach.
const execGuestSocket = `
[ "$(id -un)" = "$1" ] && [ "$(id -u)" = "$2" ] || exit 125
store=$(podman --remote=false info --format "$4") && [ "$store" = "$3" ] || exit 125
exec podman --url "unix://$5" system dial-stdio
`

type execSSHConn struct {
	reader, writer *os.File
	closeProcess   func()
}

func (c *execSSHConn) Read(p []byte) (int, error)  { return c.reader.Read(p) }
func (c *execSSHConn) Write(p []byte) (int, error) { return c.writer.Write(p) }
func (c *execSSHConn) CloseWrite() error           { return c.writer.Close() }
func (c *execSSHConn) Close() error                { c.closeProcess(); return nil }

func (c *execSSHConn) LocalAddr() net.Addr  { return &net.UnixAddr{} }
func (c *execSSHConn) RemoteAddr() net.Addr { return &net.UnixAddr{} }

func (c *execSSHConn) SetDeadline(t time.Time) error {
	return errors.Join(c.SetReadDeadline(t), c.SetWriteDeadline(t))
}

func (c *execSSHConn) SetReadDeadline(t time.Time) error  { return c.reader.SetReadDeadline(t) }
func (c *execSSHConn) SetWriteDeadline(t time.Time) error { return c.writer.SetWriteDeadline(t) }
