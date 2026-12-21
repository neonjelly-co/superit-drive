package harness

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// WebSocket opens a WebSocket at path as the client's page would, with its Origin. It returns the refusal's status when
// the Drive does not open one. The connection ends with the test.
func (c *Client) WebSocket(t *testing.T, path string) (ws *websocket.Conn, status int) {
	t.Helper()
	h := c.headers.Clone()
	if c.origin != "" {
		h.Set("Origin", c.origin)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ws, res, err := websocket.Dial(ctx, c.base+path, &websocket.DialOptions{HTTPHeader: h})
	if err != nil {
		if res == nil {
			t.Fatal(err)
		}
		return nil, res.StatusCode
	}
	ws.SetReadLimit(64 << 20)
	t.Cleanup(func() { _ = ws.CloseNow() })
	return ws, http.StatusSwitchingProtocols
}
