package protocol

import (
	"bytes"
	"encoding/binary"
	"errors"
	"io"
	"testing"
)

// oneByteReader 故意每次 Read 只吐出 1 个字节，用来极限模拟 TCP 拆包。
type oneByteReader struct {
	r io.Reader
}

func (o *oneByteReader) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}
	return o.r.Read(p[:1])
}

func TestWriteAndReadFrame_RoundTrip(t *testing.T) {
	cases := []Frame{
		{Type: TypeChat, Payload: []byte("hello world")},
		{Type: TypePing, Payload: nil}, // 空载荷心跳帧
		{Type: TypePrivate, Payload: []byte(`{"to":"bob","msg":"secret"}`)},
	}

	// 1. 连续写入同一个 Buffer（模拟 TCP 粘包）
	var buf bytes.Buffer
	for _, f := range cases {
		if err := WriteFrame(&buf, f); err != nil {
			t.Fatalf("WriteFrame(%+v) failed: %v", f, err)
		}
	}

	// 2. 从同一个 Buffer 连续读取，验证不会粘连
	for i, want := range cases {
		got, err := ReadFrame(&buf)
		if err != nil {
			t.Fatalf("case %d ReadFrame() failed: %v", i, err)
		}
		if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) {
			t.Errorf("case %d got (%d, %q), want (%d, %q)", i, got.Type, got.Payload, want.Type, want.Payload)
		}
	}

	// 3. 读空后再次读取应返回 io.EOF
	if _, err := ReadFrame(&buf); !errors.Is(err, io.EOF) {
		t.Errorf("expected io.EOF after draining buffer, got %v", err)
	}
}

func TestReadFrame_SplitPacketsOneByteAtATime(t *testing.T) {
	want := Frame{Type: TypeChat, Payload: []byte("tcp fragmentation test 中文测试")}
	var buf bytes.Buffer
	if err := WriteFrame(&buf, want); err != nil {
		t.Fatalf("WriteFrame failed: %v", err)
	}

	// 套上每次只吐 1 字节的 Reader，测试极端拆包还原能力
	got, err := ReadFrame(&oneByteReader{r: &buf})
	if err != nil {
		t.Fatalf("ReadFrame with oneByteReader failed: %v", err)
	}
	if got.Type != want.Type || !bytes.Equal(got.Payload, want.Payload) {
		t.Errorf("got (%d, %q), want (%d, %q)", got.Type, got.Payload, want.Type, want.Payload)
	}
}

func TestFrame_OversizedPayloadRejected(t *testing.T) {
	// 1. 发送端拦截超大 Payload
	tooBig := make([]byte, MaxPayloadSize+1)
	var buf bytes.Buffer
	if err := WriteFrame(&buf, Frame{Type: TypeChat, Payload: tooBig}); err == nil {
		t.Errorf("expected WriteFrame to reject oversized payload")
	}

	// 2. 接收端拦截恶意包头（声明 100MB 长度，绝不能尝试分配内存）
	var maliciousHeader [HeaderSize]byte
	maliciousHeader[0] = byte(TypeChat)
	binary.BigEndian.PutUint32(maliciousHeader[1:HeaderSize], 100*1024*1024)

	if _, err := ReadFrame(bytes.NewReader(maliciousHeader[:])); err == nil {
		t.Errorf("expected ReadFrame to reject oversized header length")
	}
}

func TestReadFrame_TruncatedStreamReturnsUnexpectedEOF(t *testing.T) {
	var buf bytes.Buffer
	_ = WriteFrame(&buf, Frame{Type: TypeChat, Payload: []byte("hello world")})

	// 故意砍掉最后 3 个字节，模拟对方突然断网
	raw := buf.Bytes()
	truncated := raw[:len(raw)-3]

	if _, err := ReadFrame(bytes.NewReader(truncated)); !errors.Is(err, io.ErrUnexpectedEOF) {
		t.Errorf("expected io.ErrUnexpectedEOF, got %v", err)
	}
}
