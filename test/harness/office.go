package harness

import (
	"bufio"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// OfficeImage is the Superit Office the tests run, the version the lists in internal/office/messages.go were made from.
// SUPERIT_DRIVE_TEST_OFFICE_IMAGE puts another in its place, to see what a new version needs before it is taken.
const OfficeImage = "ghcr.io/neonjelly-co/superit-office:0.1.1"

// Office is a running Superit Office, and the settings of a Drive that uses it.
type Office struct {
	// URL is the editor itself, as only the Drive and the reverse proxy reach it.
	URL string
	// Env are the Drive's settings, with a host of its own for guests and visitors (OfficeGuests).
	Env map[string]string
}

// OfficeGuests is the host outsiders reach the editor at, through the Drive.
const OfficeGuests = "office-guests.test"

// StartOffice starts the real Superit Office in Docker, for one Drive that runs with its Env. It stops when the test
// ends. The first time, Docker fetches the image (about 600 MB).
func StartOffice(t *testing.T) *Office {
	t.Helper()
	ready(t)
	image := os.Getenv("SUPERIT_DRIVE_TEST_OFFICE_IMAGE")
	if image == "" {
		image = OfficeImage
	}
	// The editor calls the Drive, which runs on this computer: in Docker on Linux that is the bridge's address, and in
	// Docker Desktop this computer's own.
	host := "127.0.0.1"
	if runtime.GOOS == "linux" {
		host = "0.0.0.0"
	}
	l, err := net.Listen("tcp", host+":0")
	if err != nil {
		t.Fatal(err)
	}
	listen := l.Addr().String()
	l.Close()
	_, port, _ := net.SplitHostPort(listen)
	wopi := "http://superit-drive:" + port

	run := exec.Command("docker", "run", "-d", "--rm", "--label", "superit-drive-test=1", "--memory=1536m",
		"-p", "127.0.0.1::9980", "--add-host", "superit-drive:host-gateway",
		"-e", "aliasgroup1="+wopi, "-e", "server_name=office.test", "-e", "DONT_GEN_SSL_CERT=true",
		"-e", "extra_params=--o:ssl.enable=false --o:ssl.termination=true --o:net.frame_ancestors=https://drive.test "+
			"--o:admin_console.enable=false --o:logging.level=warning --o:num_prespawn_children=1", image)
	var stderr strings.Builder
	run.Stderr = &stderr
	out, err := run.Output()
	if err != nil {
		t.Fatalf("starting Superit Office: %v: %s", err, stderr.String())
	}
	c := &container{id: strings.TrimSpace(string(out))}
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := exec.Command("docker", "logs", "--tail", "40", c.id).CombinedOutput()
			t.Logf("Superit Office's log:\n%s", logs)
		}
		c.stop()
	})
	at, err := exec.Command("docker", "port", c.id, "9980/tcp").Output()
	if err != nil {
		t.Fatal("docker port:", err)
	}
	o := &Office{URL: "http://" + strings.TrimSpace(strings.Split(string(at), "\n")[0])}
	EventuallyWithin(t, 2*time.Minute, "Superit Office answers", func() bool {
		res, err := http.Get(o.URL + "/hosting/discovery")
		if err != nil {
			return false
		}
		res.Body.Close()
		return res.StatusCode == http.StatusOK
	})
	o.Env = map[string]string{
		"DRIVE_ADDRESS": "https://drive.test", "DRIVE_OFFICE_URL": "https://office.test",
		"DRIVE_OFFICE_DISCOVERY_URL": o.URL + "/hosting/discovery", "DRIVE_WOPI_LISTEN": listen, "DRIVE_WOPI_ADDRESS": wopi,
		"DRIVE_OUTSIDE_OFFICE_URL": "https://" + OfficeGuests,
	}
	return o
}

// A Socket is a browser's WebSocket, as the editor's page has one.
type Socket struct {
	conn net.Conn
	mu   sync.Mutex
	said []string
	over bool
}

// OpenSocket opens a WebSocket at the path of the server at url, which knows it by host.
func OpenSocket(t *testing.T, url, host, origin, path string) (*Socket, error) {
	t.Helper()
	conn, err := net.Dial("tcp", strings.TrimPrefix(url, "http://"))
	if err != nil {
		return nil, err
	}
	t.Cleanup(func() { conn.Close() })
	fmt.Fprintf(conn, "GET %s HTTP/1.1\r\nHost: %s\r\nOrigin: %s\r\nUpgrade: websocket\r\nConnection: Upgrade\r\n"+
		"Sec-WebSocket-Version: 13\r\nSec-WebSocket-Key: dGhlIHNhbXBsZSBub25jZQ==\r\n\r\n", path, host, origin)
	r := bufio.NewReader(conn)
	res, err := http.ReadResponse(r, nil)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusSwitchingProtocols {
		return nil, fmt.Errorf("the WebSocket was answered with %s", res.Status)
	}
	s := &Socket{conn: conn}
	go s.listen(r)
	return s, nil
}

func (s *Socket) listen(r *bufio.Reader) {
	var message []byte
	for {
		var head [2]byte
		_, err := io.ReadFull(r, head[:])
		size := uint64(head[1] & 0x7f)
		switch size {
		case 126:
			var n [2]byte
			_, err = io.ReadFull(r, n[:])
			size = uint64(binary.BigEndian.Uint16(n[:]))
		case 127:
			var n [8]byte
			_, err = io.ReadFull(r, n[:])
			size = binary.BigEndian.Uint64(n[:])
		}
		part := make([]byte, min(size, 64<<20))
		if err == nil {
			_, err = io.ReadFull(r, part)
		}
		s.mu.Lock()
		if op := head[0] & 0x0f; err != nil || op == 8 {
			s.over = true
			s.mu.Unlock()
			return
		} else if op < 8 {
			if message = append(message, part...); head[0]&0x80 != 0 {
				s.said, message = append(s.said, string(message)), nil
			}
		}
		s.mu.Unlock()
	}
}

// Send sends a message.
func (s *Socket) Send(t *testing.T, message string) {
	t.Helper()
	frame := []byte{0x81}
	if len(message) < 126 {
		frame = append(frame, 0x80|byte(len(message)))
	} else {
		frame = binary.BigEndian.AppendUint16(append(frame, 0x80|126), uint16(len(message)))
	}
	var mask [4]byte
	_, _ = rand.Read(mask[:])
	frame = append(frame, mask[:]...)
	for i := range len(message) {
		frame = append(frame, message[i]^mask[i%4])
	}
	if _, err := s.conn.Write(frame); err != nil {
		t.Fatalf("sending %.40q: %v", message, err)
	}
}

// Heard waits for a message that starts with start, and returns the last that did.
func (s *Socket) Heard(t *testing.T, start string) string {
	t.Helper()
	found := ""
	EventuallyWithin(t, time.Minute, fmt.Sprintf("the editor says %q", start), func() bool {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, m := range s.said {
			if strings.HasPrefix(m, start) {
				found = m
			}
		}
		return found != ""
	})
	return found
}

// Close ends it, as closing the page does.
func (s *Socket) Close() { s.conn.Close() }

// Over says whether the other side ended it.
func (s *Socket) Over() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.over
}
