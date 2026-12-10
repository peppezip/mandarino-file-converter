//go:build linux

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// chooseFiles asks which documents to add at the end of a PDF ("Add"), with
// the desktop's own file chooser: kdialog on KDE, otherwise zenity (GNOME and
// most others) or yad. It returns nil if the user cancels.
func chooseFiles(title, dir string, exts []string) ([]string, error) {
	var pats []string
	for _, e := range exts {
		pats = append(pats, "*."+e, "*."+strings.ToUpper(e))
	}
	kde := strings.Contains(strings.ToUpper(os.Getenv("XDG_CURRENT_DESKTOP")), "KDE")
	var cmd *exec.Cmd
	zenityArgs := func(bin string) *exec.Cmd {
		return exec.Command(bin, "--file-selection", "--multiple", "--separator=\n",
			"--title="+title, "--filename="+dir+"/",
			"--file-filter=PDF and images | "+strings.Join(pats, " "), "--file-filter=All files | *")
	}
	kdialog := func() *exec.Cmd {
		return exec.Command("kdialog", "--title", title, "--getopenfilename", dir,
			strings.Join(pats, " ")+"|PDF and images", "--multiple", "--separate-output")
	}
	switch {
	case kde && has("kdialog"):
		cmd = kdialog()
	case has("zenity"):
		cmd = zenityArgs("zenity")
	case has("yad"):
		cmd = zenityArgs("yad")
	case has("kdialog"):
		cmd = kdialog()
	default:
		return nil, errors.New(`"Add" needs a file chooser: install zenity (sudo apt install zenity)`)
	}
	out, err := cmd.Output()
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return nil, nil // cancelled
		}
		return nil, err
	}
	var files []string
	for _, line := range strings.Split(string(out), "\n") {
		if line = strings.TrimSpace(line); line != "" && filepath.IsAbs(line) {
			files = append(files, line)
		}
	}
	return files, nil
}

// has reports whether a program is on the PATH.
func has(bin string) bool {
	_, err := exec.LookPath(bin)
	return err == nil
}
