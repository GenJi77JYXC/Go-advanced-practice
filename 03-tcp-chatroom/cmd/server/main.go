// Command server starts the TCP chatroom server.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/GenJi77JYXC/Go-advanced-practice/03-tcp-chatroom/internal/chat"
)

func main() {
	addr := flag.String("addr", ":9000", "TCP listen address")
	readTimeout := flag.Duration("read-timeout", 30*time.Second, "idle/heartbeat read timeout")
	writeTimeout := flag.Duration("write-timeout", 5*time.Second, "frame write timeout")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	srv := chat.NewServer(chat.Config{
		Addr:         *addr,
		ReadTimeout:  *readTimeout,
		WriteTimeout: *writeTimeout,
	})

	fmt.Printf("Chat server listening on %s (read-timeout=%s)...\n", *addr, *readTimeout)
	if err := srv.ListenAndServe(ctx); err != nil {
		fmt.Fprintf(os.Stderr, "Server error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Server shut down gracefully.")
}
