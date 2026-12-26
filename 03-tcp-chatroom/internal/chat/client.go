// Package chat implements the TCP chatroom server.
package chat

import (
	"net"
	"sync"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/protocol"
)

const sendBufferSize = 64

type inboundMsg struct {
	client *Client
	frame  protocol.Frame
}

type Client struct {
	hub          *Hub
	conn         net.Conn
	send         chan protocol.Frame
	nick         string // 仅允许 Hub 协程读写
	readTimeout  time.Duration
	writeTimeout time.Duration
	closeOnce    sync.Once
}

func (c *Client) closeConn() {
	c.closeOnce.Do(func() {
		_ = c.conn.Close()
	})
}

func (c *Client) readPump(wg *sync.WaitGroup) {
	defer func() {
		select {
		case c.hub.unregister <- c:
		case <-c.hub.done:
		}
		c.closeConn()
		wg.Done()
	}()
	for {
		if c.readTimeout > 0 {
			if err := c.conn.SetReadDeadline(time.Now().Add(c.readTimeout)); err != nil {
				return
			}
		}

		frame, err := protocol.ReadFrame(c.conn)
		if err != nil {
			return
		}

		select {
		case c.hub.inbound <- inboundMsg{client: c, frame: frame}:
		case <-c.hub.done:
			return
		}
	}
}

func (c *Client) writePump(wg *sync.WaitGroup) {
	defer func() {
		c.closeConn()
		wg.Done()
	}()

	for frame := range c.send {
		if c.writeTimeout > 0 {
			if err := c.conn.SetWriteDeadline(time.Now().Add(c.writeTimeout)); err != nil {
				return
			}
		}
		if err := protocol.WriteFrame(c.conn, frame); err != nil {
			return
		}
	}
}
