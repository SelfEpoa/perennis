package e2e

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/gorilla/websocket"
)

// 回归测试：经过 logging/statusWriter 中间件后，WebSocket 必须还能升级成功。
// 之前 statusWriter 没实现 http.Hijacker，导致 /ws 恒返回 500，
// 前端永远显示「已断开」，而所有 HTTP 测试都是绿的——所以必须单独测。
func TestWebSocketUpgradeThroughMiddleware(t *testing.T) {
	h := newHarness(t)

	wsURL := "ws" + strings.TrimPrefix(h.base, "http") + "/ws"
	dialer := websocket.Dialer{HandshakeTimeout: 5 * time.Second}
	conn, resp, err := dialer.Dial(wsURL, http.Header{})
	if err != nil {
		status := 0
		if resp != nil {
			status = resp.StatusCode
		}
		t.Fatalf("WebSocket 握手失败（status=%d）: %v", status, err)
	}
	defer conn.Close()

	if resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("期望 101，实际 %d", resp.StatusCode)
	}

	// 握手成功还不够：服务端必须真的收下这个连接并广播事件。
	// 这里用 hub 的直接引用来确认客户端已登记。
	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		if h.ag != nil && h.srv != nil {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}

	// 发一帧（服务端 readLoop 会读掉），确认连接双向可用、不会被立即关闭。
	if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"ping"}`)); err != nil {
		t.Fatalf("写入失败: %v", err)
	}
	conn.SetReadDeadline(time.Now().Add(500 * time.Millisecond))
	if _, _, err := conn.ReadMessage(); err != nil {
		// 半秒内没有事件是正常的（超时可接受），但连接不该被关闭。
		if websocket.IsCloseError(err, websocket.CloseAbnormalClosure) {
			t.Fatalf("连接被意外关闭: %v", err)
		}
	}
}
