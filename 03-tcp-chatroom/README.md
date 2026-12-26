# 03-tcp-chatroom

基于 Go 语言标准库从零实现的轻量级高并发 TCP 聊天室（服务端 + 交互式客户端），重点实践自定义二进制协议解决 TCP 粘包/拆包、Hub-Client 无锁并发调度、慢客户端隔离剔除、心跳保活与优雅停机。

## 核心特性

- **自定义二进制帧协议（解决 TCP 粘包 / 拆包）**：
    - 采用定长 5 字节包头（`1B MsgType + 4B BigEndian Length`）+ 变长载荷格式；
    - 解码端使用 `io.ReadFull` 精确读取包头与载荷，并在分配内存前校验最大载荷上限（`64KB`）防止恶意超大包 OOM 攻击。
- **无锁 Hub 调度 + 读写双泵分离**：
    - `Hub` 单协程独占管理在线花名册与昵称索引（$O(1)$ 查询私聊与重名校验），彻底消除广播时的锁竞争与死锁风险；
    - 每个连接独立运行 `readPump` 与 `writePump` 协程，配合无缓冲 `register` 握手与 `hub.done` 退出广播信号，确保零协程泄漏；
    - 广播投递采用 `select + default` 非阻塞写入，发送队列（`64`）满时立即剔除慢客户端，防止个别卡顿连接拖垮全服。
- **心跳保活与僵尸连接清理**：
    - 客户端定时发送 `Ping` 帧，服务端收到任何有效帧自动刷新 `SetReadDeadline` 并回复 `Pong`；
    - 断网或空闲超时自动断开连接并清理资源。
- **完整聊天指令与优雅停机**：
    - 支持群聊广播、修改昵称（`/nick`）、点对点私聊（`/dm`）、在线名单查询（`/who`）及退出（`/quit`）；
    - 监听 `SIGINT` / `SIGTERM`（`Ctrl+C`），停机时关闭监听器、断开所有在线客户端并等待所有读写协程安全退出。

## 目录结构

```text
03-tcp-chatroom/
├── cmd/
│   ├── server/main.go          # 服务端入口：参数解析与 Ctrl+C 优雅停机
│   └── client/main.go          # 终端交互客户端：单写协程、心跳协程与指令解析
├── internal/
│   ├── protocol/
│   │   ├── frame.go            # 5 字节包头二进制帧编解码
│   │   └── frame_test.go       # 粘包、1 字节极端拆包、超长包攻击与断流测试
│   └── chat/
│       ├── client.go           # Client 抽象、readPump / writePump 与 closeOnce
│       ├── hub.go              # Hub 事件循环、广播、私聊、改名与慢客户端剔除
│       ├── server.go           # TCP Listen/Serve 拆分与 WaitGroup 优雅停机
│       └── hub_test.go         # 端到端聊天流程、心跳超时、net.Pipe 慢客户端与协程泄漏测试
├── go.mod
└── README.md
```

## 快速开始

### 1. 启动服务端

```powershell
# 默认监听 :9000，空闲心跳超时 30s
go run ./cmd/server

# 自定义监听端口与超时时间
go run ./cmd/server -addr :9000 -read-timeout 30s -write-timeout 5s
```

### 2. 启动多个交互式客户端

```powershell
# 终端 A（指定初始昵称 alice）
go run ./cmd/client -addr 127.0.0.1:9000 -nick alice

# 终端 B（指定初始昵称 bob）
go run ./cmd/client -addr 127.0.0.1:9000 -nick bob
```

## 客户端命令说明

| 指令 | 说明 | 示例 |
| :--- | :--- | :--- |
| `<文本>` | 发送群聊消息给其他在线用户 | `hello everyone` |
| `/nick <name>` | 修改当前昵称（1~20 字符，不含空格，自动防重名） | `/nick alice2` |
| `/dm <user> <msg>` | 向指定在线用户发送私聊消息 | `/dm bob 悄悄话` |
| `/who` | 查看当前所有在线用户列表 | `/who` |
| `/quit` | 退出聊天室 | `/quit` |

## 命令行参数说明

**服务端（`cmd/server`）**

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-addr` | `:9000` | TCP 监听地址 |
| `-read-timeout` | `30s` | 空闲/心跳读取超时时间 |
| `-write-timeout` | `5s` | 单帧写入超时时间 |

**客户端（`cmd/client`）**

| 参数 | 默认值 | 说明 |
| :--- | :--- | :--- |
| `-addr` | `127.0.0.1:9000` | 聊天室服务端地址 |
| `-nick` | `""` | 连入后自动设置的初始昵称 |
| `-ping` | `10s` | 心跳 `Ping` 发送间隔 |

## 运行单元测试

```powershell
go test -race -v ./...
```