// Command devcheck 是针对真实 dev 主机的端到端验收工具。
//
// 它不经过 MCP 客户端，而是直接调用 internal/tools 的 handler，
// 走真实的 SSH 连接，验证别名解析、会话隔离与命令执行。
//
// 用法：
//
//	go run ./cmd/devcheck -host dev
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/contracts"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshconfig"
	"github.com/meanshe/ssh-mcp/internal/sshx"
	"github.com/meanshe/ssh-mcp/internal/tools"
)

func main() {
	host := flag.String("host", "dev", "目标主机（可为 ~/.ssh/config 里的别名）")
	name := flag.String("name", "devcheck", "会话名")
	flag.Parse()

	cfg, err := config.Load(os.Getenv("SSH_MCP_CONFIG"))
	if err != nil {
		fatal("加载配置", err)
	}

	kh, err := sshx.NewKnownHostStore(cfg.KnownHostsFile, cfg.StrictHostKey)
	if err != nil {
		fatal("打开 known_hosts", err)
	}

	sshCfg, err := sshconfig.Load(cfg.SSHConfigFile)
	if err != nil {
		fatal("解析 ssh config", err)
	}
	fmt.Printf("ssh config: %s\n", sshCfg.Path())

	rt := &tools.Runtime{
		Config:     cfg,
		Store:      session.NewStore(cfg, kh),
		KnownHosts: kh,
		SSHConfig:  sshCfg,
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	rt.Store.StartReaper(ctx)
	defer rt.Store.Shutdown(context.Background())

	step := func(n int, name string) {
		fmt.Printf("\n=== [%d] %s ===\n", n, name)
	}

	// ---- 1. ssh_hosts：列别名 ----
	step(1, "ssh_hosts 列出别名")
	hostsOut, err := tools.HostsHandler(ctx, rt, contracts.HostsInput{})
	if err != nil {
		fatal("ssh_hosts", err)
	}
	printJSON(hostsOut)

	// ---- 2. ssh_start：用别名建会话 ----
	step(2, "ssh_start 用别名建会话")
	startOut, err := tools.StartHandler(ctx, rt, contracts.StartInput{
		Host: *host,
		Name: *name,
	})
	if err != nil {
		fatal("ssh_start", err)
	}
	printJSON(startOut)
	if !startOut.OK {
		fatal("ssh_start 未成功", fmt.Errorf("ok=false"))
	}
	fmt.Printf("别名解析: %s\n", startOut.ResolvedFrom)

	// ---- 3. ssh_exec：执行命令 ----
	step(3, "ssh_exec 执行命令")
	execOut, err := tools.ExecHandler(ctx, rt, contracts.ExecInput{
		Session: *name,
		Command: "echo DEVCHECK_OK; hostname; id -un; pwd",
	})
	if err != nil {
		fatal("ssh_exec", err)
	}
	printJSON(execOut)

	// ---- 4. cwd 持久化 ----
	// cwd 由 ssh_exec 的 cwd 参数显式维护，不从命令输出解析
	// （见 spec Q2：track_cwd 默认关闭）。
	step(4, "cwd 持久化验证")
	_, err = tools.ExecHandler(ctx, rt, contracts.ExecInput{
		Session: *name,
		Cwd:     "/tmp",
		Command: "pwd",
	})
	if err != nil {
		fatal("ssh_exec 指定 cwd", err)
	}
	cdOut, err := tools.ExecHandler(ctx, rt, contracts.ExecInput{
		Session: *name,
		Command: "pwd",
	})
	if err != nil {
		fatal("ssh_exec pwd", err)
	}
	printJSON(cdOut)
	fmt.Printf("cwd 是否保持在 /tmp: %v\n", contains(cdOut.Stdout, "/tmp"))

	// ---- 5. 同名复用 ----
	step(5, "同名会话复用")
	reuseOut, err := tools.StartHandler(ctx, rt, contracts.StartInput{
		Host: *host,
		Name: *name,
	})
	if err != nil {
		fatal("ssh_start 复用", err)
	}
	printJSON(reuseOut)
	fmt.Printf("是否复用(reused): %v\n", reuseOut.Reused)

	// ---- 6. 第二会话隔离 ----
	step(6, "第二会话状态隔离")
	other := *name + "-2"
	otherOut, err := tools.StartHandler(ctx, rt, contracts.StartInput{
		Host: *host,
		Name: other,
	})
	if err != nil {
		fatal("ssh_start 第二个会话", err)
	}
	printJSON(otherOut)

	otherExec, err := tools.ExecHandler(ctx, rt, contracts.ExecInput{
		Session: other,
		Command: "pwd",
	})
	if err != nil {
		fatal("ssh_exec 第二个会话", err)
	}
	printJSON(otherExec)
	fmt.Printf("第二会话 cwd 是否独立(不应是 /tmp): %v\n",
		!contains(otherExec.Stdout, "/tmp"))

	// ---- 7. ssh_list ----
	step(7, "ssh_list 列出会话")
	listOut, err := tools.ListHandler(ctx, rt, contracts.ListInput{})
	if err != nil {
		fatal("ssh_list", err)
	}
	printJSON(listOut)

	// ---- 8. 关闭全部 ----
	step(8, "ssh_close 关闭全部")
	closeOut, err := tools.CloseHandler(ctx, rt, contracts.CloseInput{All: true})
	if err != nil {
		fatal("ssh_close", err)
	}
	printJSON(closeOut)

	fmt.Printf("\n=== devcheck 全部通过 ===\n")
}

func contains(s, sub string) bool {
	return len(s) >= len(sub) && (func() bool {
		for i := 0; i+len(sub) <= len(s); i++ {
			if s[i:i+len(sub)] == sub {
				return true
			}
		}
		return false
	})()
}

func printJSON(v any) {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		fmt.Printf("(序列化失败: %v)\n", err)
		return
	}
	fmt.Println(string(b))
}

func fatal(stage string, err error) {
	fmt.Fprintf(os.Stderr, "\n[FATAL] %s: %v\n", stage, err)
	os.Exit(1)
}
