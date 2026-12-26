package cmd

import (
	"fmt"
	"io"
	"path/filepath"

	"watchtower/internal/chatstore"
	"watchtower/internal/config"
)

// chatFilesRoot is where the chat engine keeps attached files (the chat
// engine's FilesDir, cmd/sync.go).
func chatFilesRoot(cfg *config.Config) string {
	return filepath.Join(cfg.WorkspaceDir(), chatstore.FilesDirName)
}

// removeChatFolders removes the file folders of chats whose rows a committed
// delete took (a goal reset or undo, a target or project delete; #3014). It
// runs after the commit and never undoes it: a folder that stays is named by
// class only and left to the chat engine's orphan sweep at its next turn.
func removeChatFolders(cfg *config.Config, ids []int64, warn io.Writer) {
	root := chatFilesRoot(cfg)
	for _, id := range ids {
		if err := chatstore.RemoveConversationFiles(root, id); err != nil {
			fmt.Fprintf(warn, "warning: a deleted chat's file folder stayed on disk (%T); the next chat turn removes it\n", err)
		}
	}
}
