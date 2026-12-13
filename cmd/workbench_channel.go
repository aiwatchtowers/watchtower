package cmd

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/spf13/cobra"

	"watchtower/internal/agentbus"
	"watchtower/internal/db"
	"watchtower/internal/workbenchfolders"
)

var workbenchChannelCmd = &cobra.Command{
	Use:   "channel",
	Short: "Channels of a workbench: bench, target:<id> and group:<name>",
	Long: "post writes to a channel as this terminal session ($WATCHTOWER_TERMINAL_SESSION_ID), as the MCP tool\n" +
		"post_to_channel does (agents use the tools; the CLI is for tests). read lists a channel's unread posts, or\n" +
		"the workbench's groups without --channel, as read_channel does; outside a terminal session it moves no cursor.",
}

var (
	channelFlagWorkbench int64
	channelFlagChannel   string
	channelFlagTextStdin bool
	channelFlagSinceID   int64
	channelFlagLimit     int
	channelFlagJSON      bool
)

func init() {
	post := &cobra.Command{Use: "post", Short: "Post to a channel as this terminal session", Args: cobra.NoArgs,
		RunE: runWorkbenchChannelPost}
	post.Flags().BoolVar(&channelFlagTextStdin, "text-stdin", false, "read the post from stdin (required)")
	read := &cobra.Command{Use: "read", Short: "Read a channel's unread posts, or list the groups", Args: cobra.NoArgs,
		RunE: runWorkbenchChannelRead}
	read.Flags().Int64Var(&channelFlagSinceID, "since-id", 0, "re-read the posts after this id (moves no cursor)")
	read.Flags().IntVar(&channelFlagLimit, "limit", 0, "most posts to return")
	for _, c := range []*cobra.Command{post, read} {
		c.Flags().Int64Var(&channelFlagWorkbench, "workbench", 0, "the workbench id (required)")
		c.Flags().StringVar(&channelFlagChannel, "channel", "", "bench, target:<id> or group:<name>")
		c.Flags().BoolVar(&channelFlagJSON, "json", false, "output JSON")
		workbenchChannelCmd.AddCommand(c)
	}
	workbenchCmd.AddCommand(workbenchChannelCmd)
}

type channelPostOutput struct {
	PostID  int64  `json:"post_id"`
	Channel string `json:"channel"`
}

// channelRefused answers a refusal like messageRefused: with --json an
// ok:false-style result carrying its code, exit 1 either way.
func channelRefused(cmd *cobra.Command, err error) error {
	var r *workbenchfolders.Refusal
	if !errors.As(err, &r) {
		return err
	}
	if channelFlagJSON {
		if werr := writeJSON(cmd.OutOrStdout(), sessionStartRefusal{ErrorCode: r.Code, Error: r.Error()}); werr != nil {
			return werr
		}
	}
	return &exitCodeError{code: 1, err: r}
}

// channelSession is the calling terminal session (0 outside one), refused
// when it belongs to another workbench.
func channelSession(database *db.DB, workbench int64) (int64, error) {
	caller, err := envTerminalSession(os.LookupEnv)
	if err != nil || caller == 0 {
		return 0, err
	}
	var own sql.NullInt64
	err = database.QueryRow(`SELECT project_id FROM terminal_sessions WHERE id = ? AND `+db.NotDeletingSQL, caller).Scan(&own)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return 0, fmt.Errorf("reading terminal session %d: %w", caller, err)
	}
	if !own.Valid || own.Int64 != workbench {
		return 0, usageError("inside terminal session %d only its own workbench's channels can be used", caller)
	}
	return caller, nil
}

func runWorkbenchChannelPost(cmd *cobra.Command, _ []string) error {
	if channelFlagWorkbench <= 0 {
		return usageError("--workbench: a positive workbench id is required")
	}
	if channelFlagChannel == "" {
		return usageError("--channel is required")
	}
	if !channelFlagTextStdin {
		return usageError("--text-stdin is required: the post is read from stdin, never argv")
	}
	from, err := envTerminalSession(os.LookupEnv)
	if err != nil {
		return err
	}
	if from == 0 {
		return usageError("post runs inside a terminal session (%s): a post needs a sender", terminalSessionEnv)
	}
	b, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), maxMessageBytes+1))
	if err != nil {
		return fmt.Errorf("reading the post from stdin: %w", err)
	}
	if len(b) > maxMessageBytes {
		return usageError("--text-stdin: the post is over %d bytes", maxMessageBytes)
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	if _, err := channelSession(database, channelFlagWorkbench); err != nil {
		return err
	}
	ctx := cmdContext(cmd)
	ch, err := agentbus.ParseChannel(ctx, database, channelFlagWorkbench, channelFlagChannel)
	if err != nil {
		return channelRefused(cmd, err)
	}
	id, err := agentbus.Post(ctx, database, channelFlagWorkbench, from, ch, string(b), time.Now())
	if err != nil {
		return channelRefused(cmd, err)
	}
	out := channelPostOutput{PostID: id, Channel: ch.Name}
	if channelFlagJSON {
		return writeJSON(cmd.OutOrStdout(), out)
	}
	fmt.Fprintf(cmd.OutOrStdout(), "post: %d\nchannel: %s\n", out.PostID, out.Channel)
	return nil
}

func runWorkbenchChannelRead(cmd *cobra.Command, _ []string) error {
	if channelFlagWorkbench <= 0 {
		return usageError("--workbench: a positive workbench id is required")
	}
	if channelFlagSinceID < 0 || channelFlagLimit < 0 {
		return usageError("--since-id and --limit cannot be negative")
	}
	_, database, err := openJiraCmdDB()
	if err != nil {
		return err
	}
	defer database.Close()
	session, err := channelSession(database, channelFlagWorkbench)
	if err != nil {
		return err
	}
	ctx := cmdContext(cmd)
	var ch *agentbus.Channel
	if channelFlagChannel != "" {
		c, err := agentbus.ParseChannel(ctx, database, channelFlagWorkbench, channelFlagChannel)
		if err != nil {
			return channelRefused(cmd, err)
		}
		ch = &c
	}
	var since *int64
	if cmd.Flags().Changed("since-id") {
		since = &channelFlagSinceID
	}
	res, err := agentbus.Read(ctx, database, channelFlagWorkbench, session, ch, since, channelFlagLimit)
	if err != nil {
		return channelRefused(cmd, err)
	}
	if channelFlagJSON {
		// The text is the wrapped one, the same as read_channel answers: no
		// consumer gets a post without the "another agent's words" header.
		for i := range res.Posts {
			res.Posts[i].Text = agentbus.WrapPost(res.Posts[i])
		}
		return writeJSON(cmd.OutOrStdout(), res)
	}
	for _, p := range res.Posts {
		fmt.Fprintf(cmd.OutOrStdout(), "#%d %s\n%s\n", p.ID, p.Channel, agentbus.WrapPost(p))
	}
	for _, g := range res.Groups {
		fmt.Fprintf(cmd.OutOrStdout(), "%s: %d posts\n", g.Channel, g.Posts)
	}
	if res.More {
		fmt.Fprintln(cmd.OutOrStdout(), "more: true")
	}
	return nil
}
