package podman

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"strings"
	"syscall"
	"testing"
	"unsafe"
)

func TestExecTerminal(t *testing.T) {
	master, err := os.OpenFile("/dev/ptmx", os.O_RDWR, 0)
	if err != nil {
		t.Skipf("PTY unavailable: %v", err)
	}
	defer master.Close()
	var unlock int32
	if err := execIoctl(master, syscall.TIOCSPTLCK, unsafe.Pointer(&unlock)); err != nil {
		t.Fatal(err)
	}
	var number uint32
	if err := execIoctl(master, syscall.TIOCGPTN, unsafe.Pointer(&number)); err != nil {
		t.Fatal(err)
	}
	slave, err := os.OpenFile(fmt.Sprintf("/dev/pts/%d", number), os.O_RDWR|syscall.O_NOCTTY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer slave.Close()
	size := struct{ rows, columns, x, y uint16 }{rows: 24, columns: 80}
	if err := execIoctl(slave, syscall.TIOCSWINSZ, unsafe.Pointer(&size)); err != nil {
		t.Fatal(err)
	}

	terminal := execTerminalFor(slave, slave)
	if terminal == nil || execTerminalFor(slave, io.Discard) != nil || execTerminalFor(strings.NewReader(""), slave) != nil {
		t.Fatal("TTY requires both terminal stdin and terminal stdout")
	}
	var before syscall.Termios
	if err := execIoctl(slave, getExecTermios, unsafe.Pointer(&before)); err != nil {
		t.Fatal(err)
	}
	client, service := net.Pipe()
	defer service.Close()
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer service.Close()
		request, err := http.ReadRequest(bufio.NewReader(service))
		if err != nil {
			t.Error(err)
			return
		}
		defer request.Body.Close()
		var start struct {
			Tty    bool
			Height uint16 `json:"h"`
			Width  uint16 `json:"w"`
		}
		if err := json.NewDecoder(request.Body).Decode(&start); err != nil ||
			!start.Tty || start.Height != 24 || start.Width != 80 {
			t.Errorf("TTY start = %+v, %v", start, err)
		}
		var during syscall.Termios
		if err := execIoctl(slave, getExecTermios, unsafe.Pointer(&during)); err != nil ||
			during.Lflag&(syscall.ICANON|syscall.ECHO|syscall.ISIG) != 0 {
			t.Errorf("terminal was not in raw mode: %v", err)
		}
		fmt.Fprint(service, "HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: tcp\r\n\r\nraw\r\n")
	}()
	var stdout, stderr bytes.Buffer
	api := execAPI{dial: func(context.Context) (execConn, error) { return terminalTestConn{client}, nil }}
	if err := api.attach(t.Context(), "/test", terminal, strings.NewReader(""), &stdout, &stderr); err != nil {
		t.Fatal(err)
	}
	<-done
	if stdout.String() != "raw\r\n" || stderr.Len() != 0 {
		t.Errorf("TTY stdout = %q, stderr = %q", &stdout, &stderr)
	}
	var after syscall.Termios
	if err := execIoctl(slave, getExecTermios, unsafe.Pointer(&after)); err != nil || after != before {
		t.Errorf("terminal mode was not restored: %v", err)
	}
}

type terminalTestConn struct{ net.Conn }

func (terminalTestConn) CloseWrite() error { return nil }
