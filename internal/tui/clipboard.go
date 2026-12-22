package tui

import (
	"fmt"
	"os/exec"
	"strings"
)

// copyToLocalClipboard attempts to copy text using local-only clipboard
// utilities (WSL clip.exe, Wayland wl-copy, or X11 xclip/xsel).
func copyToLocalClipboard(text string) (string, error) {
	type candidate struct {
		bin  string
		args []string
	}
	candidates := []candidate{
		{bin: "clip.exe"},
		{bin: "pbcopy"},
		{bin: "wl-copy"},
		{bin: "xclip", args: []string{"-selection", "clipboard"}},
		{bin: "xsel", args: []string{"--clipboard", "--input"}},
	}

	for _, c := range candidates {
		path, err := exec.LookPath(c.bin)
		if err != nil {
			continue
		}
		cmd := exec.Command(path, c.args...)
		cmd.Stdin = strings.NewReader(text)
		if err := cmd.Run(); err == nil {
			return fmt.Sprintf("Copied payload to clipboard via %s (%d bytes)", c.bin, len(text)), nil
		}
	}

	return "", fmt.Errorf("no local clipboard tool available (tried clip.exe, pbcopy, wl-copy, xclip, xsel)")
}
