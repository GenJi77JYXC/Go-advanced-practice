// Package protocol defines the chatroom wire protocol.
package protocol

import (
	"encoding/binary"
	"fmt"
	"io"
)

const (
	HeaderSize     = 5
	MaxPayloadSize = 64 * 1024 // 单条消息最大 64KB
)

type MsgType uint8

const (
	TypeChat    MsgType = 1 // 群聊消息
	TypePrivate MsgType = 2 // 私聊消息
	TypeNick    MsgType = 3 // 修改昵称
	TypeWho     MsgType = 4 // 查询在线用户列表
	TypeSystem  MsgType = 5 // 系统通知（上线/下线/报错）
	TypePing    MsgType = 6 // 心跳请求
	TypePong    MsgType = 7 // 心跳响应
)

type Frame struct {
	Type    MsgType
	Payload []byte
}

func WriteFrame(w io.Writer, f Frame) error {
	if len(f.Payload) > MaxPayloadSize {
		return fmt.Errorf("payload length too large: %d (max %d)", len(f.Payload), MaxPayloadSize)
	}

	buf := make([]byte, HeaderSize+len(f.Payload))
	buf[0] = byte(f.Type)
	binary.BigEndian.PutUint32(buf[1:HeaderSize], uint32(len(f.Payload)))
	copy(buf[HeaderSize:], f.Payload)
	_, err := w.Write(buf)
	return err
}

func ReadFrame(r io.Reader) (Frame, error) {
	var header [HeaderSize]byte
	_, err := io.ReadFull(r, header[:])
	if err != nil {
		return Frame{}, err
	}

	msgType := MsgType(header[0])
	length := binary.BigEndian.Uint32(header[1:HeaderSize])

	if length > MaxPayloadSize {
		return Frame{}, fmt.Errorf("payload length too large: %d", length)
	}

	if length == 0 {
		return Frame{Type: msgType}, nil
	}
	payload := make([]byte, length)
	_, err = io.ReadFull(r, payload)
	if err != nil {
		return Frame{}, err
	}
	return Frame{Type: msgType, Payload: payload}, nil
}
