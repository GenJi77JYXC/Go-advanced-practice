// Command client connects to a TCP chatroom server.
package main

import (
	"bufio"
	"context"
	"flag"
	"fmt"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/protocol"
)

func main() {
	addr := flag.String("addr", "127.0.0.1:9000", "chat server address")
	nick := flag.String("nick", "", "initial nickname (optional)")
	pingInterval := flag.Duration("ping", 10*time.Second, "heartbeat ping interval")
	flag.Parse()

	conn, err := net.DialTimeout("tcp", *addr, 5*time.Second)
	if err != nil {
		fmt.Fprintf(os.Stderr, "Failed to connect %s: %v\n", *addr, err)
		os.Exit(1)
	}
	defer conn.Close()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	sendCh := make(chan protocol.Frame, 32)

	// 1. 单写协程：串行写入业务消息和心跳包
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case f := <-sendCh:
				_ = conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
				if err := protocol.WriteFrame(conn, f); err != nil {
					stop()
					return
				}
			}
		}
	}()

	// 2. 读协程：持续接收服务端推来的消息（自动静默过滤 TypePong）
	go func() {
		for {
			f, err := protocol.ReadFrame(conn)
			if err != nil {
				if ctx.Err() == nil {
					fmt.Println("\n[!] Disconnected from server.")
					stop()
				}
				return
			}
			if f.Type == protocol.TypePong {
				continue // 心跳回包不在屏幕上刷屏
			}
			fmt.Printf("\r%s\n> ", string(f.Payload))
		}
	}()

	// 3. 心跳协程：定期发送 TypePing 刷新服务端 ReadDeadline
	if *pingInterval > 0 {
		go func() {
			ticker := time.NewTicker(*pingInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					select {
					case sendCh <- protocol.Frame{Type: protocol.TypePing}:
					default:
					}
				}
			}
		}()
	}

	// 如果命令行指定了初始昵称，连上后立刻发一条改名指令
	if strings.TrimSpace(*nick) != "" {
		sendCh <- protocol.Frame{Type: protocol.TypeNick, Payload: []byte(strings.TrimSpace(*nick))}
	}

	fmt.Println("Connected! Commands: /nick <name> | /dm <user> <msg> | /who | /quit")
	fmt.Print("> ")

	// 4. 后台读取终端输入，让主循环能被 ctx.Done() 瞬间唤醒退出
	lines := make(chan string)
	go func() {
		scanner := bufio.NewScanner(os.Stdin)
		for scanner.Scan() {
			select {
			case lines <- scanner.Text():
			case <-ctx.Done():
				return
			}
		}
		close(lines)
	}()

	for {
		select {
		case <-ctx.Done():
			return
		case line, ok := <-lines:
			if !ok {
				return
			}
			text := strings.TrimSpace(line)
			if text == "" {
				fmt.Print("> ")
				continue
			}

			var frame protocol.Frame
			switch {
			case text == "/quit":
				fmt.Println("Bye!")
				return
			case text == "/who":
				frame = protocol.Frame{Type: protocol.TypeWho}
			case strings.HasPrefix(text, "/nick "):
				frame = protocol.Frame{Type: protocol.TypeNick, Payload: []byte(strings.TrimPrefix(text, "/nick "))}
			case strings.HasPrefix(text, "/dm "):
				frame = protocol.Frame{Type: protocol.TypePrivate, Payload: []byte(strings.TrimPrefix(text, "/dm "))}
			default:
				frame = protocol.Frame{Type: protocol.TypeChat, Payload: []byte(text)}
			}

			select {
			case sendCh <- frame:
			case <-ctx.Done():
				return
			}
			fmt.Print("> ")
		}
	}
}
