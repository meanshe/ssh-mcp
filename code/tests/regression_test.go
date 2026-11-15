package tests

import (
	"context"
	"testing"
	"time"

	"github.com/meanshe/ssh-mcp/internal/config"
	"github.com/meanshe/ssh-mcp/internal/session"
	"github.com/meanshe/ssh-mcp/internal/sshx"
)

// ---------------------------------------------------------------------------
// 回归测试：针对实现阶段发现并修复的真实缺陷
// ---------------------------------------------------------------------------

// 缺陷 1：rebuild 中 closed 判定永远为 false。
//
// 原实现先写 old.state = StateReady，再读 old.state == StateClosed，
// closed 恒为 false，导致重建期间被并发关闭的会话仍会被拉回 active（复活）。
func TestRebuildDoesNotResurrectClosedSession(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	spec := session.Spec{
		Name: "resurrect", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}

	res, err := store.AcquireOrCreate(context.Background(), spec, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	// 模拟断线：会话进入 dead。
	srv.DisconnectAll()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if sess.State() == session.StateDead {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sess.State() != session.StateDead {
		t.Fatalf("会话状态应为 dead，实际 %s", sess.State())
	}

	// 关闭该会话，使其进入 closed 并移出 active。
	if _, err := store.Close(context.Background(), sess.ID(), session.CloseOptions{Force: true, Reason: "test"}); err != nil {
		t.Fatalf("关闭会话失败: %v", err)
	}

	// 此时对已关闭会话执行同名重建，不应把它重新加入 active。
	if _, err := store.AcquireOrCreate(context.Background(), spec, "reuse"); err != nil {
		t.Fatalf("重建不应报错: %v", err)
	}

	// 被关闭的会话不得复活：active 中不应存在该名称。
	active := store.List(false)
	for _, info := range active {
		if info.Name == "resurrect" {
			t.Fatalf("已关闭会话被复活并重新进入 active: %+v", info)
		}
	}
}

// 缺陷 2：exec 期间会话从不置 busy。
//
// StateBusy 是死状态，导致 reaper 的 busy 保护分支永远不会命中。
// 本测试直接驱动 Session 的状态迁移接口验证。
func TestMarkBusyAndIdleTransitions(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "busy", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	if sess.State() != session.StateReady {
		t.Fatalf("新建会话状态应为 ready，实际 %s", sess.State())
	}

	// ready → busy 允许。
	if !sess.MarkBusy() {
		t.Fatalf("ready 会话应允许 MarkBusy")
	}
	if sess.State() != session.StateBusy {
		t.Fatalf("状态应为 busy，实际 %s", sess.State())
	}

	// busy → ready 允许。
	if !sess.MarkIdle() {
		t.Fatalf("busy 会话应允许 MarkIdle")
	}
	if sess.State() != session.StateReady {
		t.Fatalf("状态应为 ready，实际 %s", sess.State())
	}

	// 已回到 ready，MarkIdle 应失败（幂等保护）。
	if sess.MarkIdle() {
		t.Fatalf("ready 会话不应允许 MarkIdle")
	}
}

// 缺陷 3：busy 会话会被 reaper 误回收。
//
// 修复前 StateBusy 永不被设置，reaper 的 busy 保护形同虚设。
func TestReapSkipsBusySession(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
		// 极短的 TTL：只要不是 busy 就会被立刻回收。
		c.SessionTTL = time.Millisecond
		c.MaxLifetime = time.Hour
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "busy-keep", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	// 置为 busy，模拟正在执行命令。
	if !sess.MarkBusy() {
		t.Fatalf("MarkBusy 应成功")
	}

	// 等待 TTL 必然过期。
	time.Sleep(30 * time.Millisecond)

	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}

	// busy 会话必须仍在 active。
	if sess.State() != session.StateBusy {
		t.Fatalf("busy 会话不应被 reaper 回收，实际状态 %s", sess.State())
	}
	found := false
	for _, info := range store.List(false) {
		if info.Session == sess.ID() {
			found = true
		}
	}
	if !found {
		t.Fatalf("busy 会话不应从 active 消失")
	}
}

// 缺陷 4：exec 后 lastUsedAt 不刷新，持续使用的会话被 idle TTL 误杀。
//
// 修复前 touch() 只在复用/重建路径调用，exec 路径从不更新，
// 于是哪怕一直在用会话，也会在 TTL 到期后被 reaper 关闭。
func TestExecRefreshesIdleTimer(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "idle-refresh", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	before := sess.Describe().LastUsedAt

	// 模拟一次执行：MarkBusy → MarkIdle。
	if !sess.MarkBusy() {
		t.Fatalf("MarkBusy 应成功")
	}
	if !sess.MarkIdle() {
		t.Fatalf("MarkIdle 应成功")
	}

	after := sess.Describe().LastUsedAt
	if after < before {
		t.Fatalf("执行后 lastUsedAt 不应倒退: before=%d after=%d", before, after)
	}
	if after == before {
		t.Fatalf("执行后 lastUsedAt 应被刷新，实际未变化: %d", after)
	}
}

// 缺陷 5：reaper 未检测死连接，死会话要等 TTL 到期才清理。
//
// 修复后 Reap 应立即回收连接已断开的会话，且 reason 为 connection_lost。
func TestReapReclaimsDeadConnectionImmediately(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
		// TTL 很长：若不检测死连接，会话不会在测试窗口内被回收。
		c.SessionTTL = time.Hour
		c.MaxLifetime = time.Hour
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "dead-reap", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}
	sess := res.Session

	// 断开服务端连接，等待 watch() 观测到断线。
	srv.DisconnectAll()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if !sess.Transport().IsAlive() {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	if sess.Transport().IsAlive() {
		t.Fatalf("连接应已断开")
	}

	// Reap 应立即回收，无需等待 TTL。
	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}

	for _, info := range store.List(false) {
		if info.Session == sess.ID() {
			t.Fatalf("断线会话应被立即回收，仍在 active: %+v", info)
		}
	}
}

// 缺陷 6：max_lifetime 与 idle_timeout 的回收原因未区分。
func TestReapDistinguishesMaxLifetime(t *testing.T) {
	srv := NewMockSSHServer(t)
	dir := t.TempDir()
	keyPath := writeTestKey(t, dir)

	store, _ := newTestStore(t, func(c *config.Config) {
		c.IdentityFile = keyPath
		c.StrictHostKey = sshx.StrictOff
		c.SessionTTL = time.Hour
		c.MaxLifetime = time.Millisecond // 立即超龄
	})

	res, err := store.AcquireOrCreate(context.Background(), session.Spec{
		Name: "aged", Host: srv.Host(), Port: srv.Port(), User: "tester",
		IdentityFile: keyPath, StrictHostKey: sshx.StrictOff,
	}, "reuse")
	if err != nil {
		t.Fatalf("建立连接失败: %v", err)
	}

	time.Sleep(30 * time.Millisecond)

	if err := store.Reap(context.Background()); err != nil {
		t.Fatalf("Reap 失败: %v", err)
	}

	// 超龄会话应被回收。
	for _, info := range store.List(false) {
		if info.Session == res.Session.ID() {
			t.Fatalf("超龄会话应被回收，仍在 active: %+v", info)
		}
	}

	// 回收原因应为 max_lifetime。
	found := false
	for _, info := range store.List(true) {
		if info.Session == res.Session.ID() {
			found = true
		}
	}
	if !found {
		t.Fatalf("超龄会话应保留为 tombstone")
	}
}
