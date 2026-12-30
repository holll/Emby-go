package server

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"time"

	"github.com/coder/websocket"
	"github.com/gin-gonic/gin"

	"emby-go/internal/store"
)

const (
	// wsReadLimit 限制单条入站消息；客户端动作消息都很小，协议没有更大的入站负载。
	wsReadLimit = 32 << 10
	// wsWriteTimeout 给每条事件一个有限写预算，慢客户端不会无限占住变更请求。
	wsWriteTimeout = 5 * time.Second
	// wsShutdownTimeout 是向所有在线连接投递停机事件的总预算。
	wsShutdownTimeout = 3 * time.Second
)

var wsShutdownFrame = []byte(`{"MessageType":"ServerShuttingDown","Data":""}`)

type wsMessage struct {
	MessageType string `json:"MessageType"`
	Data        any    `json:"Data"`
}

type wsUserDataChanged struct {
	UserID       string  `json:"UserId"`
	UserDataList []gin.H `json:"UserDataList"`
}

type wsClient struct {
	conn    *websocket.Conn
	userID  int64
	token   string
	session bool
}

// wsHub 只保存经过 requireAuth 的连接；订阅按用户隔离，停机后不再接纳新连接。
type wsHub struct {
	mu           sync.Mutex
	clients      map[int64]map[*wsClient]struct{}
	shuttingDown bool
}

func newWSHub() *wsHub {
	return &wsHub{clients: make(map[int64]map[*wsClient]struct{})}
}

func (h *wsHub) add(c *wsClient) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shuttingDown {
		return false
	}
	set := h.clients[c.userID]
	if set == nil {
		set = make(map[*wsClient]struct{})
		h.clients[c.userID] = set
	}
	set[c] = struct{}{}
	return true
}

func (h *wsHub) remove(c *wsClient) {
	h.mu.Lock()
	defer h.mu.Unlock()
	set := h.clients[c.userID]
	delete(set, c)
	if len(set) == 0 {
		delete(h.clients, c.userID)
	}
}

func (h *wsHub) subscribers(userID int64) []*wsClient {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.shuttingDown {
		return nil
	}
	set := h.clients[userID]
	out := make([]*wsClient, 0, len(set))
	for c := range set {
		out = append(out, c)
	}
	return out
}

func (h *wsHub) shutdown() {
	h.mu.Lock()
	if h.shuttingDown {
		h.mu.Unlock()
		return
	}
	h.shuttingDown = true
	var clients []*wsClient
	for _, set := range h.clients {
		for c := range set {
			clients = append(clients, c)
		}
	}
	h.clients = nil
	h.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), wsShutdownTimeout)
	defer cancel()
	for _, c := range clients {
		_ = c.conn.Write(ctx, websocket.MessageText, wsShutdownFrame)
		_ = c.conn.CloseNow()
	}
}

// embyWebSocket 是 /embywebsocket（含 /emby 前缀）的 WebSocket 升级端点。
// 鉴权完全复用 requireAuth；认证信息不进日志，连接只接收服务端事件。
func (a *App) embyWebSocket(c *gin.Context) {
	release, ok := a.beginWorkerHTTP(c)
	if !ok {
		return
	}
	defer release()

	conn, err := websocket.Accept(c.Writer, c.Request, nil)
	if err != nil {
		return
	}
	kind, _ := c.Get(credentialKindKey)
	client := &wsClient{
		conn:    conn,
		userID:  a.currentUserID(c),
		token:   requestToken(c),
		session: kind == credentialSession,
	}
	if !a.ws.add(client) {
		// 升级已完成但停机已经启动：连接从未进入在线集合，直接关闭，不等待握手、不补发事件。
		_ = conn.CloseNow()
		return
	}
	defer func() {
		a.ws.remove(client)
		_ = conn.CloseNow()
	}()

	slog.Info("WebSocket 已连接", "route", c.FullPath())
	conn.SetReadLimit(wsReadLimit)
	for {
		// 客户端动作帧（如 Context）当前不改变服务端状态；读取只为驱动库的
		// ping/pong 与关闭处理，直到连接断开或 BeginShutdown 将其关闭。
		if _, _, err := conn.Read(a.rootCtx); err != nil {
			return
		}
	}
}

// notifyUserDataChanged 只向目标用户自己的连接发送官方 UserDataChanged 信封。
// 每条连接发送前重新验证凭据：撤销、过期、用户删除后不再投递并断开。
func (a *App) notifyUserDataChanged(userID, movieID int64, data store.UserData) {
	payload, err := json.Marshal(wsMessage{
		MessageType: "UserDataChanged",
		Data: wsUserDataChanged{
			UserID:       strconv.FormatInt(userID, 10),
			UserDataList: []gin.H{a.userDataJSON(movieID, data)},
		},
	})
	if err != nil {
		return
	}
	for _, client := range a.ws.subscribers(userID) {
		_, err := a.db.RequestCredentialUser(client.token, userID, client.session)
		if errors.Is(err, store.ErrUserNotFound) {
			a.ws.remove(client)
			_ = client.conn.CloseNow()
			continue
		}
		if err != nil {
			continue
		}
		ctx, cancel := context.WithTimeout(context.Background(), wsWriteTimeout)
		err = client.conn.Write(ctx, websocket.MessageText, payload)
		cancel()
		if err != nil {
			a.ws.remove(client)
			_ = client.conn.CloseNow()
		}
	}
}
