package chat

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/protocol"
)

type Hub struct {
	clients    map[*Client]struct{} // 在线客户端花名册（仅 Hub 单协程读写，无需加锁）
	nicks      map[string]*Client   // 昵称 -> Client 索引，O(1) 查私聊与防重名
	register   chan *Client
	unregister chan *Client
	inbound    chan inboundMsg
	done       chan struct{}
	nextID     int
}

func NewHub() *Hub {
	return &Hub{
		clients:    make(map[*Client]struct{}),
		nicks:      make(map[string]*Client), // 无缓冲能保证 Accept 协程把 client 塞进去的那一瞬间，Hub 协程一定已经接手并把它放进 h.clients 了，绝对不会出现“刚塞进缓冲队列，服务正好停机导致没被清理”的极端竞态
		register:   make(chan *Client),
		unregister: make(chan *Client, 16),
		inbound:    make(chan inboundMsg, 128),
		done:       make(chan struct{}),
	}
}

func (h *Hub) Run(ctx context.Context) {
	defer close(h.done) // 通知所有 readPump：Hub 已经下班，别再往 channel 发消息了

	for {
		select {
		case <-ctx.Done():
			// 服务端优雅停机：踢掉所有在线用户并关闭 send，让所有 writePump/readPump 自动收队
			for c := range h.clients {
				h.removeClient(c)
			}
			return
		case c := <-h.register:
			h.handleRegister(c)
		case c := <-h.unregister:
			h.handleUnregister(c)
		case msg := <-h.inbound:
			h.handleInbound(msg)
		}
	}
}

func (h *Hub) removeClient(c *Client) bool {
	if _, ok := h.clients[c]; !ok {
		return false // 已经被移除过了，直接忽略
	}
	delete(h.clients, c)
	delete(h.nicks, c.nick)
	close(c.send) // 关闭 send，writePump 的 range 循环会立刻结束
	c.closeConn() // 关闭 TCP 连接，阻塞在 ReadFrame 的 readPump 会立刻唤醒退出
	return true
}

func (h *Hub) sendToClient(c *Client, f protocol.Frame) {
	select {
	case c.send <- f:
	default:
		h.removeClient(c)
	}
}

func (h *Hub) broadcast(f protocol.Frame, exclude *Client) {
	for c := range h.clients {
		if c == exclude {
			continue
		}
		h.sendToClient(c, f)
	}
}

func (h *Hub) handleRegister(c *Client) {
	base := strings.TrimSpace(c.nick)
	if base == "" {
		for {
			h.nextID++
			candidate := fmt.Sprintf("guest-%d", h.nextID)
			if _, exists := h.nicks[candidate]; !exists {
				c.nick = candidate
				break
			}
		}
	} else if _, exists := h.nicks[base]; exists {
		for {
			h.nextID++
			candidate := fmt.Sprintf("%s-%d", base, h.nextID)
			if _, exists := h.nicks[candidate]; !exists {
				c.nick = candidate
				break
			}
		}
	} else {
		c.nick = base
	}
	h.clients[c] = struct{}{}
	h.nicks[c.nick] = c

	h.sendToClient(c, protocol.Frame{
		Type:    protocol.TypeSystem,
		Payload: []byte("welcome, your nick is " + c.nick),
	})

	h.broadcast(protocol.Frame{
		Type:    protocol.TypeSystem,
		Payload: []byte("* " + c.nick + " joined"),
	}, c)

}

func (h *Hub) handleUnregister(c *Client) {
	nick := c.nick
	if h.removeClient(c) {
		h.broadcast(protocol.Frame{
			Type:    protocol.TypeSystem,
			Payload: []byte("* " + nick + " left"),
		}, c)
	}
}

func (h *Hub) handleInbound(msg inboundMsg) {
	if _, ok := h.clients[msg.client]; !ok {
		return
	}

	switch msg.frame.Type {
	case protocol.TypePing:
		h.sendToClient(msg.client, protocol.Frame{
			Type:    protocol.TypePong,
			Payload: []byte("pong"),
		})
	case protocol.TypeChat:
		text := strings.TrimSpace(string(msg.frame.Payload))
		if text != "" {
			msg.frame.Payload = []byte(fmt.Sprintf("[%s]: %s", msg.client.nick, text))
			h.broadcast(msg.frame, msg.client)
		}
	case protocol.TypeNick:
		newNick := strings.TrimSpace(string(msg.frame.Payload))
		if newNick == "" || len(newNick) > 20 || strings.ContainsAny(newNick, " \t\r\n") {
			h.sendToClient(msg.client, protocol.Frame{
				Type:    protocol.TypeSystem,
				Payload: []byte("invalid nick (1-20 chars, no spaces)"),
			})
			return
		}
		if newNick == msg.client.nick {
			return
		}
		if _, ok := h.nicks[newNick]; ok {
			h.sendToClient(msg.client, protocol.Frame{
				Type:    protocol.TypeSystem,
				Payload: []byte("nick already exists"),
			})
		} else {
			oldNick := msg.client.nick
			delete(h.nicks, oldNick)
			msg.client.nick = newNick
			h.clients[msg.client] = struct{}{}
			h.nicks[newNick] = msg.client
			h.sendToClient(msg.client, protocol.Frame{
				Type:    protocol.TypeSystem,
				Payload: []byte("your nick is " + newNick),
			})
			h.broadcast(protocol.Frame{
				Type:    protocol.TypeSystem,
				Payload: []byte("* " + oldNick + " is now known as " + newNick),
			}, msg.client)
		}
		// 约定载荷格式为 "目标昵称 正文"
	case protocol.TypePrivate:
		parts := strings.SplitN(strings.TrimSpace(string(msg.frame.Payload)), " ", 2)
		if len(parts) == 2 {
			targetNick := strings.TrimSpace(parts[0])
			text := strings.TrimSpace(parts[1])
			if targetNick != "" && text != "" {
				if targetClient, ok := h.nicks[targetNick]; ok {
					msg.frame.Payload = []byte(fmt.Sprintf("[DM from %s]: %s", msg.client.nick, text))
					h.sendToClient(targetClient, msg.frame)
				} else {
					h.sendToClient(msg.client, protocol.Frame{
						Type:    protocol.TypeSystem,
						Payload: []byte("target nick is offline"),
					})
				}
			}
		} else {
			h.sendToClient(msg.client, protocol.Frame{
				Type:    protocol.TypeSystem,
				Payload: []byte("invalid format \n usage: /dm <nick> <message>"),
			})
		}
	case protocol.TypeWho:
		onlineNick := make([]string, 0, len(h.nicks))
		for nick := range h.nicks {
			onlineNick = append(onlineNick, nick)
		}
		sort.Strings(onlineNick)
		h.sendToClient(msg.client, protocol.Frame{
			Type:    protocol.TypeSystem,
			Payload: []byte(fmt.Sprintf("online nick (%d): %s", len(onlineNick), strings.Join(onlineNick, ", "))),
		})
	}
}
