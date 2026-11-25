package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"syscall"
	"time"

	"github.com/spf13/cobra"

	"github.com/dlvhdr/gh-dash/v4/internal/cachedaemon"
)

var (
	daemonSocket   string
	daemonIdleExit time.Duration
	statusAsJSON   bool
)

var cacheDaemonCmd = &cobra.Command{
	Use:   "cache-daemon",
	Short: "Manage the shared GitHub cache used by all gh-dash instances",
	Long: `The cache daemon lets several gh-dash instances share one stream of GitHub
requests. Enable it with "cacheDaemon: {enabled: true}" in the config file;
instances start it on demand and it exits when none are left.`,
}

var cacheDaemonRunCmd = &cobra.Command{
	Use:   "run",
	Short: "Run the cache daemon in the foreground",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		sock := daemonSocket
		if sock == "" {
			sock = cachedaemon.DefaultSocketPath()
		}
		ln, err := cachedaemon.Listen(sock)
		if errors.Is(err, cachedaemon.ErrAlreadyRunning) {
			return nil
		}
		if err != nil {
			return err
		}

		logger := log.New(openDaemonLog(), "", log.LstdFlags)
		logger.Printf("listening on %s (pid %d)", sock, os.Getpid())
		s := cachedaemon.NewServer(cachedaemon.Options{
			IdleExit:  daemonIdleExit,
			BuildTime: cachedaemon.ExeBuildTime(),
			Logf:      logger.Printf,
		})
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		err = s.Serve(ctx, ln)
		logger.Printf("stopped")
		return err
	},
}

var cacheDaemonStatusCmd = &cobra.Command{
	Use:   "status",
	Short: "Show what the cache daemon is doing",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		client := cachedaemon.NewClient(socketOrDefault())
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		st, err := client.Status(ctx)
		if err != nil {
			return fmt.Errorf("cache daemon is not running (%w)", err)
		}
		if statusAsJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(st)
		}
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "pid %d, up %s\n", st.PID, time.Since(time.Unix(st.StartedUnix, 0)).Round(time.Second))
		fmt.Fprintf(out, "instances connected:   %d\n", st.Instances)
		fmt.Fprintf(out, "cached responses:      %d (%d kept fresh for a display)\n", st.Entries, st.Leased)
		fmt.Fprintf(out, "requests from clients: %d\n", st.Requests)
		fmt.Fprintf(out, "  served from cache:   %d\n", st.Hits)
		fmt.Fprintf(out, "  joined an in-flight: %d\n", st.Coalesced)
		fmt.Fprintf(out, "upstream requests:     %d (%d revalidated, %d failed)\n",
			st.Upstream, st.Revalidated, st.UpstreamErrors)
		names := make([]string, 0, len(st.RateLimits))
		for name := range st.RateLimits {
			names = append(names, name)
		}
		sort.Strings(names)
		for _, name := range names {
			rl := st.RateLimits[name]
			fmt.Fprintf(out, "rate limit %-8s   %d/%d left, resets %s\n", name, rl.Remaining, rl.Limit,
				time.Unix(rl.ResetUnix, 0).Format("15:04:05"))
			if p := st.Pace[name]; p > 1.05 {
				fmt.Fprintf(out, "  refreshing %.1fx slower than requested to stay within the budget\n", p)
			} else if st.Leased > 0 {
				fmt.Fprintf(out, "  refreshing at the requested interval\n")
			}
		}
		return nil
	},
}

var cacheDaemonStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop the cache daemon",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		client := cachedaemon.NewClient(socketOrDefault())
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		if err := client.Shutdown(ctx); err != nil {
			return fmt.Errorf("cache daemon is not running (%w)", err)
		}
		return nil
	},
}

func socketOrDefault() string {
	if daemonSocket != "" {
		return daemonSocket
	}
	return cachedaemon.DefaultSocketPath()
}

// openDaemonLog opens the daemon's log under the state directory, starting
// over when it grows past 1 MiB. It falls back to discarding output.
func openDaemonLog() *os.File {
	state := os.Getenv("XDG_STATE_HOME")
	if state == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return devNull()
		}
		state = filepath.Join(home, ".local", "state")
	}
	dir := filepath.Join(state, "gh-dash")
	if os.MkdirAll(dir, 0o755) != nil {
		return devNull()
	}
	path := filepath.Join(dir, "cache-daemon.log")
	flags := os.O_CREATE | os.O_WRONLY | os.O_APPEND
	if fi, err := os.Stat(path); err == nil && fi.Size() > 1<<20 {
		flags = os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	}
	f, err := os.OpenFile(path, flags, 0o644)
	if err != nil {
		return devNull()
	}
	return f
}

func devNull() *os.File {
	f, err := os.OpenFile(os.DevNull, os.O_WRONLY, 0)
	if err != nil {
		return os.Stderr
	}
	return f
}

func init() {
	cacheDaemonCmd.PersistentFlags().StringVar(&daemonSocket, "socket", "",
		"unix socket path (default $XDG_RUNTIME_DIR/gh-dash/cache.sock)")
	cacheDaemonRunCmd.Flags().DurationVar(&daemonIdleExit, "idle-exit", 3*time.Minute,
		"exit after this long with no instances connected (0 never exits)")
	cacheDaemonStatusCmd.Flags().BoolVar(&statusAsJSON, "json", false, "print the status as JSON")
	cacheDaemonCmd.AddCommand(cacheDaemonRunCmd, cacheDaemonStatusCmd, cacheDaemonStopCmd)
	rootCmd.AddCommand(cacheDaemonCmd)
}
