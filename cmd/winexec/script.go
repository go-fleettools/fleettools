package main

import (
	"encoding/base64"
	"fmt"
	"strings"
	"unicode/utf16"
)

// Every remote command is `powershell -NoProfile -NonInteractive -OutputFormat
// Text -EncodedCommand <base64>`. The base64 alphabet ([A-Za-z0-9+/=]) means
// the same thing to cmd.exe, to PowerShell and to a POSIX shell, so the SSH
// server's DefaultShell never gets to interpret a byte of what the test was
// given: the arguments travel as the bytes of a file, never as shell text.

const psPrefix = "powershell -NoProfile -NonInteractive -OutputFormat Text -EncodedCommand "

// maxCommandLine is below the 8191 characters cmd.exe accepts.
const maxCommandLine = 8000

const psHead = "$ProgressPreference='SilentlyContinue';$ErrorActionPreference='Stop'\n" +
	"$d=Join-Path ([IO.Path]::GetTempPath()) '%s'\n"

// remoteCommand wraps a script of this program for the SSH exec request.
func remoteCommand(script string) (string, error) {
	u := utf16.Encode([]rune(script))
	b := make([]byte, 0, 2*len(u))

	for _, c := range u {
		b = append(b, byte(c), byte(c>>8))
	}

	cmd := psPrefix + base64.StdEncoding.EncodeToString(b)
	if len(cmd) > maxCommandLine {
		return "", fmt.Errorf("remote command of %d characters exceeds the %d cmd.exe can take", len(cmd), maxCommandLine)
	}

	return cmd, nil
}

// prepareScript creates the fresh directory; an existing one is refused.
func prepareScript(name string) string {
	return "# winexec:prepare\n" + fmt.Sprintf(psHead, name) +
		"if(Test-Path -LiteralPath $d){exit 73}\n" +
		"New-Item -ItemType Directory -Path $d|Out-Null\n"
}

// putScript stores the bytes of its standard input at rel under the directory.
// rel is validated here and again on the host: it must stay under $d.
func putScript(name, rel string, size int64) string {
	return "# winexec:put\n" + fmt.Sprintf(psHead, name) +
		"$rel=[Text.Encoding]::UTF8.GetString([Convert]::FromBase64String('" +
		base64.StdEncoding.EncodeToString([]byte(rel)) + "'))\n" +
		"$p=[IO.Path]::GetFullPath([IO.Path]::Combine($d,$rel))\n" +
		"if(-not $p.StartsWith($d+'\\')){exit 65}\n" +
		"[IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($p))|Out-Null\n" +
		"$o=[IO.File]::Open($p,'CreateNew','Write','None')\n" +
		"try{[Console]::OpenStandardInput().CopyTo($o)}finally{$o.Dispose()}\n" +
		fmt.Sprintf("if((Get-Item -LiteralPath $p).Length -ne %d){exit 74}\n", size)
}

// runScript starts the test, waits, records its status in a file and exits
// with it. The argument string is read from args.txt as UTF-8.
func runScript(name string) string {
	return "# winexec:run\n" + fmt.Sprintf(psHead, name) +
		"try{\n" +
		"$psi=New-Object Diagnostics.ProcessStartInfo\n" +
		"$psi.FileName=Join-Path $d 'pkg\\test.exe'\n" +
		// ReadAllText strips a leading BOM, which would eat an argument that
		// starts with U+FEFF: decode the bytes, GetString keeps it.
		"$psi.Arguments=(New-Object Text.UTF8Encoding $false).GetString([IO.File]::ReadAllBytes((Join-Path $d 'args.txt')))\n" +
		"$psi.WorkingDirectory=Join-Path $d 'pkg'\n" +
		"$psi.UseShellExecute=$false\n" +
		"$p=[Diagnostics.Process]::Start($psi);$p.WaitForExit();$c=$p.ExitCode\n" +
		"[IO.File]::WriteAllText((Join-Path $d 'status'),\"winexec-status $c\")\n" +
		"exit $c\n" +
		"}catch{[Console]::Error.WriteLine('winexec: '+$_.Exception.Message);exit 70}\n"
}

// statusScript prints the status the run script recorded, or `none`.
func statusScript(name string) string {
	return "# winexec:status\n" + fmt.Sprintf(psHead, name) +
		"$f=Join-Path $d 'status'\n" +
		"if(Test-Path -LiteralPath $f){[Console]::Out.Write([IO.File]::ReadAllText($f))}else{[Console]::Out.Write('winexec-status none')}\n"
}

// cleanupScript ends every process running from the directory, then removes it.
func cleanupScript(name string) string {
	return "# winexec:cleanup\n" + fmt.Sprintf(psHead, name) +
		"for($i=0;$i -lt 10;$i++){\n" +
		"Get-Process|Where-Object{$_.Path -and $_.Path.StartsWith($d+'\\')}|Stop-Process -Force -ErrorAction SilentlyContinue\n" +
		"Start-Sleep -Milliseconds 300\n" +
		"Remove-Item -LiteralPath $d -Recurse -Force -ErrorAction SilentlyContinue\n" +
		"if(-not (Test-Path -LiteralPath $d)){exit 0}\n" +
		"}\nexit 74\n"
}

// escapeArg quotes one argument by the rules of CommandLineToArgvW, which is
// what a Go (or C) program on Windows parses its command line with.
func escapeArg(s string) string {
	if s == "" {
		return `""`
	}

	quote := strings.ContainsAny(s, " \t\n\v\"")

	var b strings.Builder

	if quote {
		b.WriteByte('"')
	}

	bs := 0

	for i := 0; i < len(s); i++ {
		switch c := s[i]; c {
		case '\\':
			bs++

			b.WriteByte(c)
		case '"':
			b.WriteString(strings.Repeat(`\`, bs+1))
			b.WriteByte(c)

			bs = 0
		default:
			bs = 0

			b.WriteByte(c)
		}
	}

	if quote {
		b.WriteString(strings.Repeat(`\`, bs))
		b.WriteByte('"')
	}

	return b.String()
}

// commandLine joins arguments for ProcessStartInfo.Arguments.
func commandLine(args []string) string {
	q := make([]string, len(args))
	for i, a := range args {
		q[i] = escapeArg(a)
	}

	return strings.Join(q, " ")
}
