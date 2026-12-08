package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/AoManoh/openace-mcp/internal/engine"
	"github.com/AoManoh/openace-mcp/internal/localengine"
	"github.com/AoManoh/openace-mcp/internal/managed"
)

// runDaemonControl 处理 `openace-mcp daemon stop|resume|gc`，返回进程退出码。
// 不带子命令的 `openace-mcp daemon` 仍是运行 daemon（managed wrapper 拉起
// daemon 用的就是这个形式），由 main 分流。
//   - stop [--reason 文本]：写停用标记并停掉 managed 地址上的 daemon；标记存在
//     期间各会话的 wrapper 不再自动拉起 daemon，检索返回写明停用原因与解除
//     命令的错误。
//   - resume：删除停用标记；下一次 openACE 调用按原流程拉起 daemon。
func runDaemonControl(args []string) int {
	return daemonControl(args, os.Stdout, os.Stderr)
}

func daemonControl(args []string, stdout io.Writer, stderr io.Writer) int {
	switch args[0] {
	case "stop":
		fs := flag.NewFlagSet("openace-mcp daemon stop", flag.ContinueOnError)
		fs.SetOutput(stderr)
		reason := fs.String("reason", "", "why the daemon is stopped (shown in the error wrappers return)")
		if err := fs.Parse(args[1:]); err != nil {
			return 2
		}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		result, err := managed.StopDaemon(ctx, *reason)
		if result.HoldPath != "" {
			fmt.Fprintf(stdout, "stop marker written: %s\n", result.HoldPath)
		}
		if err != nil {
			fmt.Fprintf(stderr, "openace-mcp daemon stop: %v\n", err)
			return 1
		}
		if result.StoppedPID > 0 {
			fmt.Fprintf(stdout, "stopped openACE daemon pid %d at %s\n", result.StoppedPID, result.Addr)
		} else {
			fmt.Fprintf(stdout, "no openACE daemon was running at %s\n", result.Addr)
		}
		fmt.Fprintln(stdout, "wrappers will not start the daemon until `openace-mcp daemon resume` is run")
		return 0
	case "resume":
		if len(args) > 1 {
			fmt.Fprintf(stderr, "openace-mcp daemon resume: unexpected arguments %q\n", args[1:])
			return 2
		}
		path, existed, err := managed.ResumeDaemon()
		if err != nil {
			fmt.Fprintf(stderr, "openace-mcp daemon resume: %v\n", err)
			return 1
		}
		if existed {
			fmt.Fprintf(stdout, "stop marker removed: %s\n", path)
		} else {
			fmt.Fprintf(stdout, "no stop marker at %s\n", path)
		}
		fmt.Fprintln(stdout, "the next openACE call starts the daemon as usual")
		return 0
	case "gc":
		return daemonGC(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "openace-mcp daemon: unknown subcommand %q; use `openace-mcp daemon` to run the daemon, or `stop` / `resume` / `gc`\n", args[0])
		return 2
	}
}

// daemonGC 处理 `openace-mcp daemon gc [--dry-run]`：列出缓存里每个工作区索引子树
// 的源目录、大小与判定。--dry-run 直接读缓存目录、只列不删，不需要 daemon（此时
// 不知道哪些子树正在被服务，正在用的子树源目录都在，判定为 present）；不带
// --dry-run 时由 managed 地址上的 daemon 执行回收，它知道哪些子树正在服务。
func daemonGC(args []string, stdout io.Writer, stderr io.Writer) int {
	fs := flag.NewFlagSet("openace-mcp daemon gc", flag.ContinueOnError)
	fs.SetOutput(stderr)
	dryRun := fs.Bool("dry-run", false, "only list index subtrees and what would be removed (reads the cache directly; no daemon needed)")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	var report engine.IndexGCReport
	if *dryRun {
		ttl, err := localengine.OrphanIndexTTLFromEnv()
		if err != nil {
			fmt.Fprintf(stderr, "openace-mcp daemon gc: %v\n", err)
			return 2
		}
		base, err := localengine.IndexSubtreesBase()
		if err == nil {
			report, err = localengine.ScanIndexSubtrees(ctx, base, ttl, nil, true, time.Now())
		}
		if err != nil {
			fmt.Fprintf(stderr, "openace-mcp daemon gc: %v\n", err)
			return 1
		}
	} else {
		client, addr := managed.ManagedDaemonClient()
		var err error
		if report, err = client.IndexGC(ctx, false); err != nil {
			fmt.Fprintf(stderr, "openace-mcp daemon gc: daemon at %s: %v\n", addr, err)
			return 1
		}
	}
	printIndexGCReport(stdout, report)
	return 0
}

// printIndexGCReport 每个子树一行：判定、总大小、可回收大小、最后写入时刻、子树名与
// 源目录；末尾按判定汇总。
func printIndexGCReport(w io.Writer, report engine.IndexGCReport) {
	const mib = 1 << 20
	totals := map[string][2]int64{}
	order := []string{}
	for _, sub := range report.Subtrees {
		fmt.Fprintf(w, "%-15s %8.1f MiB %8.1f MiB reclaimable  %s  %s  %s\n", sub.Status, float64(sub.Bytes)/mib,
			float64(sub.ReclaimableBytes)/mib, sub.LastModified.Local().Format("2006-01-02 15:04"), sub.Key, sub.Source)
		if sub.Detail != "" {
			fmt.Fprintf(w, "                detail: %s\n", sub.Detail)
		}
		if _, ok := totals[sub.Status]; !ok {
			order = append(order, sub.Status)
		}
		t := totals[sub.Status]
		totals[sub.Status] = [2]int64{t[0] + 1, t[1] + sub.ReclaimableBytes}
	}
	fmt.Fprintf(w, "dry_run=%v ttl=%s subtrees=%d\n", report.DryRun, report.TTL, len(report.Subtrees))
	for _, status := range order {
		fmt.Fprintf(w, "  %s: %d subtrees, %.1f MiB reclaimable\n", status, totals[status][0], float64(totals[status][1])/mib)
	}
	if report.DeletedBytes > 0 {
		fmt.Fprintf(w, "deleted: %.1f MiB\n", float64(report.DeletedBytes)/mib)
	}
}
