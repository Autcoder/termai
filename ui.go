package main

import (
	"bufio"
	"fmt"
	"io"
	"os"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// ANSI Styling Helpers (cleared when quiet or non-TTY / NO_COLOR)
var (
	ansiReset   = "\033[0m"
	ansiBold    = "\033[1m"
	ansiDim     = "\033[90m"
	ansiItalic  = "\033[3m"
	ansiRed     = "\033[31m"
	ansiGreen   = "\033[32m"
	ansiYellow  = "\033[33m"
	ansiBlue    = "\033[34m"
	ansiMagenta = "\033[35m"
	ansiCyan    = "\033[36m"

	quietMode bool
	ttyReader *bufio.Reader

	mdBoldRe   = regexp.MustCompile(`\*\*(.+?)\*\*`)
	mdItalicRe = regexp.MustCompile(`\*([^*\n]+?)\*`)
	mdCodeRe   = regexp.MustCompile("`([^`]+)`")
)

func isTerminal(f *os.File) bool {
	if f == nil {
		return false
	}
	stat, err := f.Stat()
	if err != nil {
		return false
	}
	return (stat.Mode() & os.ModeCharDevice) != 0
}

var interactiveTTYCheck = defaultIsInteractiveTTY

func defaultIsInteractiveTTY() bool {
	if quietMode || !isTerminal(os.Stderr) {
		return false
	}
	if isTerminal(os.Stdin) {
		return true
	}
	tty, err := os.Open("/dev/tty")
	if err == nil {
		_ = tty.Close()
		return true
	}
	return false
}

func canPromptInteractively(cf CommonFlags) bool {
	if cf.Quiet || quietMode {
		return false
	}
	return interactiveTTYCheck()
}

func stderrColorEnabled() bool {
	return os.Getenv("NO_COLOR") == "" && isTerminal(os.Stderr)
}

func resetANSIColors() {
	ansiReset = "\033[0m"
	ansiBold = "\033[1m"
	ansiDim = "\033[90m"
	ansiItalic = "\033[3m"
	ansiRed = "\033[31m"
	ansiGreen = "\033[32m"
	ansiYellow = "\033[33m"
	ansiBlue = "\033[34m"
	ansiMagenta = "\033[35m"
	ansiCyan = "\033[36m"
}

func disableANSIColors() {
	ansiReset = ""
	ansiBold = ""
	ansiDim = ""
	ansiItalic = ""
	ansiRed = ""
	ansiGreen = ""
	ansiYellow = ""
	ansiBlue = ""
	ansiMagenta = ""
	ansiCyan = ""
}

func initTerminalStyling(quiet bool) {
	quietMode = quiet
	if quiet || !stderrColorEnabled() {
		disableANSIColors()
	} else {
		resetANSIColors()
	}
}

func startSpinner(label string) func() {
	if quietMode || !isTerminal(os.Stderr) {
		return func() {}
	}
	frames := []string{"⠋", "⠙", "⠹", "⠸", "⠼", "⠴", "⠦", "⠧", "⠇", "⠏"}
	done := make(chan struct{})
	stopped := make(chan struct{})
	var once sync.Once
	start := time.Now()

	go func() {
		defer close(stopped)
		ticker := time.NewTicker(90 * time.Millisecond)
		defer ticker.Stop()
		idx := 0
		for {
			select {
			case <-done:
				fmt.Fprint(os.Stderr, "\r\033[K")
				return
			case <-ticker.C:
				elapsed := time.Since(start).Seconds()
				fmt.Fprintf(os.Stderr, "\r%s%s %s%s %s(%.1fs)%s", ansiCyan, frames[idx%len(frames)], ansiReset, label, ansiDim, elapsed, ansiReset)
				idx++
			}
		}
	}()

	return func() {
		once.Do(func() {
			close(done)
			<-stopped
		})
	}
}

func printPreviewBlock(text string, maxLines int) {
	lines := strings.Split(text, "\n")
	limit := len(lines)
	if limit > maxLines {
		limit = maxLines
	}
	for i := 0; i < limit; i++ {
		fmt.Fprintf(os.Stderr, "%s│%s %s\n", ansiDim, ansiReset, lines[i])
	}
	if len(lines) > maxLines {
		fmt.Fprintf(os.Stderr, "%s│ ... (+%d more lines)%s\n", ansiDim, len(lines)-maxLines, ansiReset)
	}
}

func renderMarkdown(md string) string {
	lines := strings.Split(md, "\n")
	var out strings.Builder
	inCode := false

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "```") {
			if !inCode {
				lang := strings.TrimPrefix(trimmed, "```")
				if lang == "" {
					lang = "code"
				}
				out.WriteString(fmt.Sprintf("%s┌─ %s ──────────────────────────%s\n", ansiDim, lang, ansiReset))
				inCode = true
			} else {
				out.WriteString(fmt.Sprintf("%s└────────────────────────────────%s\n", ansiDim, ansiReset))
				inCode = false
			}
			continue
		}

		if inCode {
			out.WriteString(fmt.Sprintf("%s│%s %s%s%s\n", ansiDim, ansiReset, ansiCyan, line, ansiReset))
			continue
		}

		if trimmed == "---" || trimmed == "***" {
			out.WriteString(fmt.Sprintf("%s────────────────────────────────────────%s\n", ansiDim, ansiReset))
			continue
		}

		if strings.HasPrefix(trimmed, "#### ") {
			title := strings.TrimPrefix(trimmed, "#### ")
			out.WriteString(fmt.Sprintf("\n%s%s• %s%s\n", ansiBold, ansiBlue, title, ansiReset))
			continue
		}
		if strings.HasPrefix(trimmed, "### ") {
			title := strings.TrimPrefix(trimmed, "### ")
			out.WriteString(fmt.Sprintf("\n%s%s▸ %s%s\n", ansiBold, ansiBlue, title, ansiReset))
			continue
		}
		if strings.HasPrefix(trimmed, "## ") {
			title := strings.TrimPrefix(trimmed, "## ")
			out.WriteString(fmt.Sprintf("\n%s%s◆ %s%s\n", ansiBold, ansiCyan, title, ansiReset))
			continue
		}
		if strings.HasPrefix(trimmed, "# ") {
			title := strings.TrimPrefix(trimmed, "# ")
			out.WriteString(fmt.Sprintf("\n%s%s█ %s%s\n", ansiBold, ansiMagenta, title, ansiReset))
			continue
		}

		// Protect inline code spans before formatting bold/italic.
		var codeSpans []string
		formatted := mdCodeRe.ReplaceAllStringFunc(line, func(match string) string {
			inner := match[1 : len(match)-1]
			token := fmt.Sprintf("\x00CODE%d\x00", len(codeSpans))
			codeSpans = append(codeSpans, ansiCyan+inner+ansiReset)
			return token
		})
		formatted = mdBoldRe.ReplaceAllString(formatted, ansiBold+"$1"+ansiReset)
		formatted = mdItalicRe.ReplaceAllString(formatted, ansiItalic+"$1"+ansiReset)
		for i, span := range codeSpans {
			formatted = strings.ReplaceAll(formatted, fmt.Sprintf("\x00CODE%d\x00", i), span)
		}

		if strings.HasPrefix(trimmed, "- ") {
			formatted = strings.Replace(formatted, "- ", ansiCyan+"• "+ansiReset, 1)
		} else if strings.HasPrefix(trimmed, "* ") {
			formatted = strings.Replace(formatted, "* ", ansiCyan+"• "+ansiReset, 1)
		}
		out.WriteString(formatted + "\n")
	}
	return strings.TrimRight(out.String(), "\n")
}

type diffOp struct {
	kind    byte // ' ', '-', '+'
	text    string
	origIdx int
	propIdx int
}

func computeLineDiffOps(origLines, propLines []string) []diffOp {
	m, n := len(origLines), len(propLines)
	if m*n > 4_000_000 {
		// Fallback for huge files: prefix/suffix trim + middle replace.
		prefix := 0
		for prefix < m && prefix < n && origLines[prefix] == propLines[prefix] {
			prefix++
		}
		suffix := 0
		for suffix < m-prefix && suffix < n-prefix && origLines[m-1-suffix] == propLines[n-1-suffix] {
			suffix++
		}
		var ops []diffOp
		for i := 0; i < prefix; i++ {
			ops = append(ops, diffOp{' ', origLines[i], i, i})
		}
		for i := prefix; i < m-suffix; i++ {
			ops = append(ops, diffOp{'-', origLines[i], i, prefix})
		}
		for j := prefix; j < n-suffix; j++ {
			ops = append(ops, diffOp{'+', propLines[j], m - suffix, j})
		}
		for k := 0; k < suffix; k++ {
			ops = append(ops, diffOp{' ', origLines[m-suffix+k], m - suffix + k, n - suffix + k})
		}
		return ops
	}

	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if origLines[i] == propLines[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	ops := make([]diffOp, 0, m+n)
	i, j := 0, 0
	for i < m && j < n {
		if origLines[i] == propLines[j] {
			ops = append(ops, diffOp{' ', origLines[i], i, j})
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			ops = append(ops, diffOp{'-', origLines[i], i, j})
			i++
		} else {
			ops = append(ops, diffOp{'+', propLines[j], i, j})
			j++
		}
	}
	for i < m {
		ops = append(ops, diffOp{'-', origLines[i], i, j})
		i++
	}
	for j < n {
		ops = append(ops, diffOp{'+', propLines[j], i, j})
		j++
	}
	return ops
}

func formatUnifiedDiff(original, proposed string) []string {
	origLines := strings.Split(original, "\n")
	propLines := strings.Split(proposed, "\n")
	ops := computeLineDiffOps(origLines, propLines)

	const ctx = 3
	var changed []int
	for idx, op := range ops {
		if op.kind != ' ' {
			changed = append(changed, idx)
		}
	}
	if len(changed) == 0 {
		return nil
	}

	type hunkRange struct{ start, end int }
	var hunks []hunkRange
	for _, c := range changed {
		s := max(c-ctx, 0)
		e := min(c+ctx, len(ops)-1)
		if len(hunks) > 0 && s <= hunks[len(hunks)-1].end+1 {
			hunks[len(hunks)-1].end = e
		} else {
			hunks = append(hunks, hunkRange{s, e})
		}
	}

	var out []string
	for _, h := range hunks {
		origStart := ops[h.start].origIdx + 1
		propStart := ops[h.start].propIdx + 1
		origCount, propCount := 0, 0
		for k := h.start; k <= h.end; k++ {
			switch ops[k].kind {
			case ' ':
				origCount++
				propCount++
			case '-':
				origCount++
			case '+':
				propCount++
			}
		}
		out = append(out, fmt.Sprintf("%s│ @@ -%d,%d +%d,%d @@%s", ansiDim, origStart, origCount, propStart, propCount, ansiReset))
		for k := h.start; k <= h.end; k++ {
			op := ops[k]
			switch op.kind {
			case '+':
				out = append(out, fmt.Sprintf("%s│ + %s%s", ansiGreen, op.text, ansiReset))
			case '-':
				out = append(out, fmt.Sprintf("%s│ - %s%s", ansiRed, op.text, ansiReset))
			default:
				out = append(out, fmt.Sprintf("%s│   %s%s", ansiDim, op.text, ansiReset))
			}
		}
	}
	return out
}

func showDiff(original, proposed string) {
	lines := formatUnifiedDiff(original, proposed)
	if len(lines) == 0 {
		fmt.Fprintf(os.Stderr, "%s│ (no changes)%s\n", ansiDim, ansiReset)
		return
	}
	for _, l := range lines {
		fmt.Fprintln(os.Stderr, l)
	}
}

func readPipedStdin() string {
	stat, err := os.Stdin.Stat()
	if err != nil {
		return ""
	}
	if (stat.Mode() & os.ModeCharDevice) == 0 {
		data, err := io.ReadAll(os.Stdin)
		if err == nil {
			return strings.TrimSpace(string(data))
		}
	}
	return ""
}

func getInteractiveReader() *bufio.Reader {
	if ttyReader != nil {
		return ttyReader
	}
	if !isTerminal(os.Stdin) {
		if tty, err := os.Open("/dev/tty"); err == nil {
			ttyReader = bufio.NewReader(tty)
			return ttyReader
		}
	}
	ttyReader = bufio.NewReader(os.Stdin)
	return ttyReader
}

func parseChoice(input string) (int, error) {
	return strconv.Atoi(strings.TrimSpace(input))
}

func promptInputEOF(label, defaultValue string) (string, bool) {
	reader := getInteractiveReader()
	if defaultValue != "" {
		fmt.Fprintf(os.Stderr, "%s [%s]: ", label, defaultValue)
	} else {
		fmt.Fprintf(os.Stderr, "%s: ", label)
	}
	text, err := reader.ReadString('\n')
	text = strings.TrimSpace(text)
	if text == "" {
		return defaultValue, err != nil && len(text) == 0
	}
	return text, false
}

func promptInput(label, defaultValue string) string {
	val, _ := promptInputEOF(label, defaultValue)
	return val
}

func confirm(label string, autoApprove bool) bool {
	if autoApprove {
		fmt.Fprintf(os.Stderr, "%s│%s %s [y/N]: y (auto)\n", ansiDim, ansiReset, label)
		return true
	}
	for {
		answer, eof := promptInputEOF(ansiDim+"│"+ansiReset+" "+label+" [y/N]", "")
		if eof {
			return false
		}
		switch strings.ToLower(answer) {
		case "y", "yes":
			return true
		case "n", "no", "":
			return false
		default:
			fmt.Fprintln(os.Stderr, "Please answer y or n.")
		}
	}
}

func confirmAction(label string, allowSessionAlways bool) (approved bool, always bool, feedback string) {
	prompt := "[y]es / [n]o / [f]eedback"
	if allowSessionAlways {
		prompt = "[y]es / [n]o / [a]lways / [f]eedback"
	}
	for {
		raw, eof := promptInputEOF(ansiDim+"│"+ansiReset+" "+label+" "+prompt, "")
		if eof {
			return false, false, "User declined (EOF)."
		}
		lower := strings.ToLower(strings.TrimSpace(raw))
		switch {
		case lower == "y" || lower == "yes":
			return true, false, ""
		case lower == "n" || lower == "no" || lower == "":
			return false, false, "User declined."
		case allowSessionAlways && (lower == "a" || lower == "always"):
			return true, true, ""
		case lower == "f" || lower == "feedback":
			fb, _ := promptInputEOF(ansiDim+"│"+ansiReset+" Feedback for agent", "")
			fb = strings.TrimSpace(fb)
			if fb == "" {
				return false, false, "User declined."
			}
			return false, false, "User rejected with feedback: " + fb
		case strings.HasPrefix(lower, "f:") || strings.HasPrefix(lower, "n:"):
			fb := strings.TrimSpace(raw[2:])
			if fb == "" {
				return false, false, "User declined."
			}
			return false, false, "User rejected with feedback: " + fb
		default:
			fmt.Fprintf(os.Stderr, "Please answer %s.\n", prompt)
		}
	}
}
