package tui

import (
	tea "github.com/charmbracelet/bubbletea"
)

// Run boots the Bubble Tea program and blocks until it exits. It returns nil
// on a clean quit (q / Ctrl+C) and an error if the program failed.
func Run(m *Model) error {
	p := tea.NewProgram(m)
	_, err := p.Run()
	return err
}
