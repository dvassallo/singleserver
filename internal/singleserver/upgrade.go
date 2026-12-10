package singleserver

import (
	"errors"
	"flag"
	"io"
	"strings"
	"time"
)

func cliUpgrade(args []string, w io.Writer) error {
	mode, args, err := commandModeFromArgs(args, noFlagValues)
	if err != nil {
		return err
	}
	fs := flag.NewFlagSet("upgrade", flag.ContinueOnError)
	fs.SetOutput(w)
	edge := fs.Bool("edge", false, "install the latest edge build from main instead of the latest release")
	if err := fs.Parse(normalizeFlagArgs(args, noFlagValues)); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return errors.New("usage: singleserver upgrade [--edge]")
	}
	channel := "stable"
	if *edge {
		channel = "edge"
	}
	if cliCanPrompt(mode) {
		proceed, err := interactivePrompter(w).askYesNo("Upgrade Single Server now?", false)
		if err != nil {
			return err
		}
		if !proceed {
			writeCheck(w, "upgrade", "installer", "canceled", "-")
			return nil
		}
	}
	install := upgradeInstallCommand(channel, upgradeShouldSkipTailscale())
	if err := commandRunFunc(10*time.Minute, "bash", "-lc", install); err != nil {
		return err
	}
	if err := commandRunFunc(15*time.Second, "systemctl", "restart", "singleserver.service"); err != nil {
		return err
	}
	writeCheck(w, "upgrade", "installer", "ok", channel)
	return cliDoctor(nil, w)
}

func upgradeInstallCommand(channel string, skipTailscale bool) string {
	envParts := []string{
		"SINGLESERVER_CHANNEL=" + channel,
		"SINGLESERVER_INSTALL_SKIP_FIRST_RUN=1",
	}
	if skipTailscale {
		envParts = append(envParts, "SINGLESERVER_SKIP_TAILSCALE=1")
	}
	return "curl -fsSL https://singleserver.com/install.sh | " + strings.Join(envParts, " ") + " sh"
}

func upgradeShouldSkipTailscale() bool {
	if truthyEnv("SINGLESERVER_SKIP_TAILSCALE") || serviceEnvTruthy("SINGLESERVER_SKIP_TAILSCALE") {
		return true
	}
	if externalTriggersEnabled() {
		return true
	}
	if _, err := commandOutputFunc(5*time.Second, "tailscale", "version"); err != nil {
		return true
	}
	return false
}
