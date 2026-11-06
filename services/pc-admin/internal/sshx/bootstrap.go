package sshx

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
	"unicode/utf16"
)

// maxCommandLine — предел командной строки cmd.exe, который наследует Windows
// OpenSSH (8191 символ), с запасом.
const maxCommandLine = 7000

// bootstrapScript — постоянный маленький скрипт, который запускается через
// -EncodedCommand. Он читает из stdin две строки: base64(JSON параметров) и
// base64(текст скрипта каталога), выполняет скрипт с параметрами в аргументе и
// печатает результат одной строкой JSON. Параметры в текст скрипта не подставляются,
// а длина командной строки от размера скрипта не зависит. Вывод — только ASCII
// (не-ASCII символы экранируются \uXXXX), поэтому кодовая страница консоли не важна.
//
// Stdin читается построчно (ReadLine дважды), а не до конца потока: OpenSSH for
// Windows 9.5 на части машин не передаёт процессу EOF, если stdin пришёл несколькими
// порциями (больше ~8 КБ), и ReadToEnd ждал бы до таймаута команды.
const bootstrapScript = `$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'
try {
  $lines = @([Console]::In.ReadLine(), [Console]::In.ReadLine())
  if ($null -eq $lines[1]) { throw 'stdin: no script' }
  $params = ConvertFrom-Json -InputObject ([Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($lines[0].Trim())))
  $body = [Text.Encoding]::UTF8.GetString([Convert]::FromBase64String($lines[1].Trim()))
  $result = & ([scriptblock]::Create($body)) $params
  $json = ConvertTo-Json -InputObject $result -Depth 6 -Compress
  $json = [regex]::Replace($json, '[^\x00-\x7F]', { param($m) '\u{0:x4}' -f [int][char]$m.Value })
  [Console]::Out.Write($json + [char]10)
} catch {
  [Console]::Error.Write('script_error: ' + $_.Exception.Message)
  exit 1
}
`

// Bootstrap собирает запуск скрипта: командную строку для SSH (константный
// powershell -EncodedCommand) и stdin (параметры и скрипт в base64). params — любое
// значение, которое сериализуется в JSON-объект; nil — пустой объект.
func Bootstrap(script string, params any) (cmdline string, stdin []byte, err error) {
	if params == nil {
		params = struct{}{}
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return "", nil, fmt.Errorf("параметры скрипта: %w", err)
	}
	if !strings.HasPrefix(string(raw), "{") {
		return "", nil, fmt.Errorf("параметры скрипта: ожидается JSON-объект")
	}
	cmdline = "powershell -NoProfile -NonInteractive -ExecutionPolicy Bypass -EncodedCommand " + encodePowerShell(bootstrapScript)
	if len(cmdline) > maxCommandLine {
		return "", nil, fmt.Errorf("командная строка длиннее %d символов", maxCommandLine)
	}
	enc := base64.StdEncoding
	stdin = []byte(enc.EncodeToString(raw) + "\n" + enc.EncodeToString([]byte(script)) + "\n")
	return cmdline, stdin, nil
}

// encodePowerShell — base64 от UTF-16LE: так PowerShell ждёт -EncodedCommand.
func encodePowerShell(script string) string {
	units := utf16.Encode([]rune(strings.ReplaceAll(script, "\r\n", "\n")))
	buf := make([]byte, 0, len(units)*2)
	for _, u := range units {
		buf = append(buf, byte(u), byte(u>>8))
	}
	return base64.StdEncoding.EncodeToString(buf)
}
