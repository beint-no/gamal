package cli

import (
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"
)

type flagDef struct {
	name   string
	short  string
	usage  string
	defVal string
	isBool bool
	set    func(string) error
}

type command struct {
	use            string
	short          string
	minArgs        int
	maxArgs        int // -1 means unlimited
	stopFlagsAtArg bool
	persistent     []flagDef
	flags          []flagDef
	subcmds        []*command
	run            func(ctx context.Context, args []string) error
}

func (c *command) name() string {
	name, _, _ := strings.Cut(c.use, " ")
	return name
}

func (c *command) findSub(name string) *command {
	for _, sub := range c.subcmds {
		if sub.name() == name {
			return sub
		}
	}
	return nil
}

func boolFlag(dst *bool, name, short, usage string) flagDef {
	return flagDef{
		name:   name,
		short:  short,
		usage:  usage,
		isBool: true,
		set: func(v string) error {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return err
			}
			*dst = b
			return nil
		},
	}
}

func stringFlag(dst *string, name, short, def, usage string) flagDef {
	*dst = def
	return flagDef{
		name:   name,
		short:  short,
		usage:  usage,
		defVal: def,
		set: func(v string) error {
			*dst = v
			return nil
		},
	}
}

func intFlag(dst *int, name, short string, def int, usage string) flagDef {
	*dst = def
	defStr := ""
	if def != 0 {
		defStr = strconv.Itoa(def)
	}
	return flagDef{
		name:   name,
		short:  short,
		usage:  usage,
		defVal: defStr,
		set: func(v string) error {
			n, err := strconv.Atoi(v)
			if err != nil {
				return err
			}
			*dst = n
			return nil
		},
	}
}

func stringSliceFlag(dst *[]string, name, short, usage string) flagDef {
	return flagDef{
		name:  name,
		short: short,
		usage: usage,
		set: func(v string) error {
			*dst = append(*dst, v)
			return nil
		},
	}
}

func (c *command) execute(ctx context.Context, args []string, out io.Writer) error {
	if out == nil {
		out = os.Stdout
	}
	path := []*command{c}
	cur := c
	var positional []string
	var showHelp bool

	// Handle `gamal help [cmd...]`
	if len(args) > 0 && args[0] == "help" {
		target := c
		for _, tok := range args[1:] {
			if strings.HasPrefix(tok, "-") {
				break
			}
			sub := target.findSub(tok)
			if sub == nil {
				return fmt.Errorf("unknown help topic %q", tok)
			}
			path = append(path, sub)
			target = sub
		}
		printHelp(out, path)
		return nil
	}

	lookup := func(long, short string) *flagDef {
		for i := range cur.flags {
			if (long != "" && cur.flags[i].name == long) || (short != "" && cur.flags[i].short == short) {
				return &cur.flags[i]
			}
		}
		for _, p := range slices.Backward(path) {
			for j := range p.persistent {
				f := &p.persistent[j]
				if (long != "" && f.name == long) || (short != "" && f.short == short) {
					return f
				}
			}
		}
		return nil
	}

	i := 0
	for i < len(args) {
		tok := args[i]
		if tok == "--" {
			positional = append(positional, args[i+1:]...)
			break
		}
		if tok == "-h" || tok == "--help" {
			showHelp = true
			i++
			continue
		}
		if strings.HasPrefix(tok, "--") {
			raw := tok[2:]
			name, val, hasEq := strings.Cut(raw, "=")
			f := lookup(name, "")
			if f == nil {
				return fmt.Errorf("unknown flag: --%s", name)
			}
			if f.isBool {
				if !hasEq {
					val = "true"
				}
				if err := f.set(val); err != nil {
					return fmt.Errorf("invalid argument %q for --%s: %w", val, name, err)
				}
				i++
				continue
			}
			if !hasEq {
				if i+1 >= len(args) {
					return fmt.Errorf("flag needs an argument: --%s", name)
				}
				i++
				val = args[i]
			}
			if err := f.set(val); err != nil {
				return fmt.Errorf("invalid argument %q for --%s: %w", val, name, err)
			}
			i++
			continue
		}
		if strings.HasPrefix(tok, "-") && len(tok) > 1 {
			shorts := tok[1:]
			for j := 0; j < len(shorts); j++ {
				ch := shorts[j : j+1]
				if ch == "h" {
					showHelp = true
					continue
				}
				f := lookup("", ch)
				if f == nil {
					return fmt.Errorf("unknown shorthand flag: -%s", ch)
				}
				if f.isBool {
					if j+1 < len(shorts) && shorts[j+1] == '=' {
						val := shorts[j+2:]
						if err := f.set(val); err != nil {
							return fmt.Errorf("invalid argument %q for -%s: %w", val, ch, err)
						}
						break
					}
					_ = f.set("true")
					continue
				}
				var val string
				rest := shorts[j+1:]
				if strings.HasPrefix(rest, "=") {
					val = rest[1:]
				} else if rest != "" {
					val = rest
				} else {
					if i+1 >= len(args) {
						return fmt.Errorf("flag needs an argument: -%s", ch)
					}
					i++
					val = args[i]
				}
				if err := f.set(val); err != nil {
					return fmt.Errorf("invalid argument %q for -%s: %w", val, ch, err)
				}
				break
			}
			i++
			continue
		}
		// Non-flag token: check subcommand if we haven't seen positional args yet.
		if len(positional) == 0 && len(cur.subcmds) > 0 {
			if sub := cur.findSub(tok); sub != nil {
				path = append(path, sub)
				cur = sub
				i++
				continue
			}
			if cur.run == nil {
				return fmt.Errorf("unknown command %q for %q", tok, commandPath(path))
			}
		}
		positional = append(positional, tok)
		i++
		if cur.stopFlagsAtArg {
			positional = append(positional, args[i:]...)
			break
		}
	}

	if showHelp || cur.run == nil {
		printHelp(out, path)
		return nil
	}
	if len(positional) < cur.minArgs {
		return fmt.Errorf("requires at least %d arg(s), only received %d", cur.minArgs, len(positional))
	}
	if cur.maxArgs >= 0 && len(positional) > cur.maxArgs {
		if cur.minArgs == cur.maxArgs {
			return fmt.Errorf("accepts %d arg(s), received %d", cur.maxArgs, len(positional))
		}
		return fmt.Errorf("accepts at most %d arg(s), received %d", cur.maxArgs, len(positional))
	}
	return cur.run(ctx, positional)
}

func commandPath(path []*command) string {
	parts := make([]string, len(path))
	for i, c := range path {
		parts[i] = c.name()
	}
	return strings.Join(parts, " ")
}

func printHelp(w io.Writer, path []*command) {
	cur := path[len(path)-1]
	if cur.short != "" {
		fmt.Fprintln(w, cur.short)
		fmt.Fprintln(w)
	}
	full := commandPath(path)
	if len(cur.subcmds) > 0 {
		fmt.Fprintf(w, "Usage:\n  %s [command]\n", full)
	} else {
		usage := full
		if _, rest, ok := strings.Cut(cur.use, " "); ok {
			usage += " " + rest
		}
		fmt.Fprintf(w, "Usage:\n  %s [flags]\n", usage)
	}
	if len(cur.subcmds) > 0 {
		fmt.Fprintln(w, "\nAvailable Commands:")
		width := 0
		for _, sub := range cur.subcmds {
			width = max(width, len(sub.name()))
		}
		for _, sub := range cur.subcmds {
			fmt.Fprintf(w, "  %-*s  %s\n", width, sub.name(), sub.short)
		}
	}
	if len(cur.flags) > 0 {
		fmt.Fprintln(w, "\nFlags:")
		printFlags(w, cur.flags)
	}
	var inherited []flagDef
	for _, p := range path {
		inherited = append(inherited, p.persistent...)
	}
	if len(inherited) > 0 {
		if len(path) == 1 {
			fmt.Fprintln(w, "\nFlags:")
		} else {
			fmt.Fprintln(w, "\nGlobal Flags:")
		}
		printFlags(w, inherited)
	}
	if len(cur.subcmds) > 0 {
		fmt.Fprintf(w, "\nUse \"%s [command] --help\" for more information about a command.\n", full)
	}
}

func printFlags(w io.Writer, defs []flagDef) {
	specs := make([]string, len(defs))
	width := 0
	for i, f := range defs {
		var s string
		if f.short != "" {
			s = "-" + f.short + ", --" + f.name
		} else {
			s = "    --" + f.name
		}
		specs[i] = s
		width = max(width, len(s))
	}
	for i, f := range defs {
		def := ""
		if f.defVal != "" {
			def = fmt.Sprintf(" (default %q)", f.defVal)
		}
		fmt.Fprintf(w, "  %-*s  %s%s\n", width, specs[i], f.usage, def)
	}
}
