package vyatta

import "strings"

func shellScript(commands ...string) string {
	return strings.Join(commands, "\n")
}

func quoteShellArgument(value string) string {
	return "'" + strings.ReplaceAll(value, "'", "'\"'\"'") + "'"
}

// Keep shell syntax in the fixed command and pass dynamic values as literal arguments.
func shellCommand(command string, args ...string) string {
	var line strings.Builder
	line.WriteString(command)
	for _, arg := range args {
		line.WriteByte(' ')
		line.WriteString(quoteShellArgument(arg))
	}
	return line.String()
}

// The device shell can override exit, so use the Bash builtin to stop the script.
func requireSuccess(command string) string {
	return command + " || builtin exit 1"
}

func discardStdout(command string) string {
	return command + " >/dev/null"
}
