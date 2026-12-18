package main

import (
	"errors"
	"fmt"
	"os"

	tea "github.com/charmbracelet/bubbletea"

	"github.com/arnaudmorin/gorrit/internal/config"
	"github.com/arnaudmorin/gorrit/internal/gerrit"
	"github.com/arnaudmorin/gorrit/internal/ui"
)

var version = "dev"

func main() {
	if len(os.Args) > 1 && (os.Args[1] == "--version" || os.Args[1] == "-v") {
		fmt.Println("gorrit", version)
		return
	}
	cfg, err := config.Load()
	if errors.Is(err, config.ErrNotFound) {
		cfg, err = setup()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	client := gerrit.New(cfg.Gerrit.URL, cfg.Gerrit.Username, cfg.Gerrit.Token)
	opts := ui.Options{
		DiffCommand:   cfg.Diff.CommandOrDefault(),
		Filters:       cfg.FiltersOrDefault(),
		BugURL:        cfg.Bugs.URLOrDefault(),
		Bots:          cfg.Messages.Bots,
		IgnoreVotes:   cfg.Votes.Ignore,
		ReviewName:    cfg.Review.NameOrDefault(),
		ReviewCommand: cfg.Review.CommandOrDefault(),
		ReviewAsk:     cfg.Review.AskOrDefault(),
		ReviewDir:     ui.ReviewDir(cfg.Gerrit.URL),
	}
	p := tea.NewProgram(ui.New(client, opts), tea.WithAltScreen(), tea.WithMouseCellMotion())
	if _, err := p.Run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
