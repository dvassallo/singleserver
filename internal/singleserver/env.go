package singleserver

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

var envStdin io.Reader = os.Stdin

func cliEnv(args []string, w io.Writer) error {
	mode, args, err := commandModeFromArgs(args, noFlagValues)
	if err != nil {
		return err
	}
	prompting := cliCanPrompt(mode)
	p := interactivePrompter(w)
	if len(args) == 0 && prompting {
		action, err := p.askChoice("Env action", []string{"set", "list", "unset"})
		if err != nil {
			return err
		}
		args = append(args, action)
	}
	if len(args) == 0 {
		return errors.New("usage: singleserver env <set|list|unset> <app> [KEY=value|KEY]")
	}

	switch args[0] {
	case "set":
		return cliEnvSet(args[1:], mode, w)
	case "list":
		return cliEnvList(args[1:], mode, w)
	case "unset":
		return cliEnvUnset(args[1:], mode, w)
	default:
		return fmt.Errorf("unknown env command %q", args[0])
	}
}

func cliEnvSet(args []string, mode cliMode, w io.Writer) error {
	fs := flag.NewFlagSet("env set", flag.ContinueOnError)
	fs.SetOutput(w)
	fromStdin := fs.Bool("stdin", false, "read value for KEY from stdin, or KEY=value lines when KEY is omitted")
	fromEnv := fs.Bool("from-env", false, "read value for KEY from the matching environment variable")
	if err := fs.Parse(normalizeFlagArgs(args, noFlagValues)); err != nil {
		return err
	}
	if *fromStdin && *fromEnv {
		return errors.New("cannot combine --stdin and --from-env")
	}

	prompting := cliCanPrompt(mode)
	p := interactivePrompter(w)
	pos := fs.Args()
	if len(pos) == 0 && prompting {
		appName, err := promptConfiguredAppName(p, "App")
		if err != nil {
			return err
		}
		pos = append(pos, appName)
	}
	if len(pos) == 0 {
		return errors.New("usage: singleserver env set <app> <KEY=value | KEY --stdin | KEY --from-env | --stdin>")
	}
	app, err := configuredApp(pos[0])
	if err != nil {
		return err
	}

	updates := map[string]string{}
	switch {
	case *fromStdin:
		if len(pos) > 2 {
			return errors.New("usage: singleserver env set <app> [KEY] --stdin")
		}
		raw, err := io.ReadAll(envStdin)
		if err != nil {
			return err
		}
		if len(pos) == 1 {
			parsed, err := parseEnvLines(string(raw))
			if err != nil {
				return err
			}
			if len(parsed) == 0 {
				return errors.New("no env vars provided on stdin")
			}
			updates = parsed
		} else {
			key, err := parseEnvKeyOnly(pos[1], "--stdin")
			if err != nil {
				return err
			}
			value := trimSingleTrailingNewline(string(raw))
			if err := validateEnvValue(key, value); err != nil {
				return err
			}
			updates[key] = value
		}
	case *fromEnv:
		if len(pos) == 1 && prompting {
			key, err := p.askRequired("Env key")
			if err != nil {
				return err
			}
			pos = append(pos, key)
		}
		if len(pos) != 2 {
			return errors.New("usage: singleserver env set <app> KEY --from-env")
		}
		key, err := parseEnvKeyOnly(pos[1], "--from-env")
		if err != nil {
			return err
		}
		value, ok := os.LookupEnv(key)
		if !ok {
			return fmt.Errorf("environment variable %s is not set", key)
		}
		if err := validateEnvValue(key, value); err != nil {
			return err
		}
		updates[key] = value
	default:
		if len(pos) < 2 && prompting {
			key, err := p.askRequired("Env key")
			if err != nil {
				return err
			}
			value, err := p.askOptional("Env value")
			if err != nil {
				return err
			}
			pos = append(pos, key+"="+value)
		}
		if len(pos) != 2 {
			return errors.New("usage: singleserver env set <app> <KEY=value | KEY --stdin | KEY --from-env | --stdin>")
		}
		key, value, err := parseKeyValue(pos[1])
		if err != nil {
			return err
		}
		if err := validateEnvValue(key, value); err != nil {
			return err
		}
		updates[key] = value
	}

	values, err := loadAppEnv(app.Name)
	if err != nil {
		return err
	}
	for key, value := range updates {
		values[key] = value
	}
	if err := writeAppEnv(app.Name, values); err != nil {
		return err
	}
	for _, key := range sortedEnvKeys(updates) {
		writeCheck(w, app.Name, "env", "ok", key, "set")
	}
	writeCheck(w, app.Name, "next", "pending", "deploy with `singleserver deploy "+app.Repo+"`")
	return nil
}

func cliEnvList(args []string, mode cliMode, w io.Writer) error {
	fs := flag.NewFlagSet("env list", flag.ContinueOnError)
	fs.SetOutput(w)
	keysOnly := fs.Bool("keys-only", false, "list variable names without values")
	if err := fs.Parse(normalizeFlagArgs(args, noFlagValues)); err != nil {
		return err
	}
	pos := fs.Args()
	if len(pos) == 0 && cliCanPrompt(mode) {
		appName, err := promptConfiguredAppName(interactivePrompter(w), "App")
		if err != nil {
			return err
		}
		pos = append(pos, appName)
	}
	if len(pos) != 1 {
		return errors.New("usage: singleserver env list <app> [--keys-only]")
	}
	app, err := configuredApp(pos[0])
	if err != nil {
		return err
	}
	values, err := loadAppEnv(app.Name)
	if err != nil {
		return err
	}
	vars := make([]EnvVarView, 0, len(values))
	for _, key := range sortedEnvKeys(values) {
		v := EnvVarView{Key: key}
		if !*keysOnly {
			v.Value = values[key]
		}
		vars = append(vars, v)
	}
	out, owned := asOutput(w)
	out.listEnv(app.Name, vars, *keysOnly)
	return flushIfOwned(out, owned)
}

func cliEnvUnset(args []string, mode cliMode, w io.Writer) error {
	prompting := cliCanPrompt(mode)
	p := interactivePrompter(w)
	if len(args) == 0 && prompting {
		appName, err := promptConfiguredAppName(p, "App")
		if err != nil {
			return err
		}
		args = append(args, appName)
	}
	if len(args) == 0 {
		return errors.New("usage: singleserver env unset <app> KEY")
	}
	app, err := configuredApp(args[0])
	if err != nil {
		return err
	}
	if len(args) < 2 && prompting {
		key, err := p.askRequired("Env key")
		if err != nil {
			return err
		}
		args = append(args, key)
	}
	if len(args) != 2 {
		return errors.New("usage: singleserver env unset <app> KEY")
	}
	key := strings.TrimSpace(args[1])
	if !envKeyPattern.MatchString(key) {
		return fmt.Errorf("invalid env key: %q", key)
	}
	values, err := loadAppEnv(app.Name)
	if err != nil {
		return err
	}
	delete(values, key)
	if err := writeAppEnv(app.Name, values); err != nil {
		return err
	}
	writeCheck(w, app.Name, "env", "ok", key, "unset")
	writeCheck(w, app.Name, "next", "pending", "deploy with `singleserver deploy "+app.Repo+"`")
	return nil
}

func parseEnvKeyOnly(arg, flagName string) (string, error) {
	if strings.Contains(arg, "=") {
		return "", fmt.Errorf("cannot pass KEY=value with %s; pass only KEY", flagName)
	}
	key := strings.TrimSpace(arg)
	if !envKeyPattern.MatchString(key) {
		return "", fmt.Errorf("invalid env key: %q", key)
	}
	return key, nil
}

func trimSingleTrailingNewline(s string) string {
	s = strings.TrimSuffix(s, "\n")
	s = strings.TrimSuffix(s, "\r")
	return s
}

func validateEnvValue(key, value string) error {
	if strings.ContainsAny(value, "\r\n") {
		return fmt.Errorf("env value for %s cannot contain newlines", key)
	}
	return nil
}

func parseEnvLines(body string) (map[string]string, error) {
	updates := map[string]string{}
	for _, rawLine := range strings.Split(body, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, err := parseKeyValue(line)
		if err != nil {
			return nil, err
		}
		if err := validateEnvValue(key, value); err != nil {
			return nil, err
		}
		updates[key] = value
	}
	return updates, nil
}
