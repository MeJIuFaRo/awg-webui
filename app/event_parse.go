package main

import (
	"encoding/json"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	eventTagPrefix  = "awg-ui-"
	eventMaxMessage = 2048
	eventRedacted   = "[redacted]"
	// An RFC5424 SD name consists of printable ASCII except space, quotes, '=' and ']'.
	eventSDName = `[\x21\x23-\x3c\x3e-\x5c\x5e-\x7e]{1,32}`
)

var (
	eventTimestamp  = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]{1,6})?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)
	eventSD         = regexp.MustCompile(`^(?:\[` + eventSDName + `(?: ` + eventSDName + `="(?:[^"\\\]\x00-\x1f\x7f]|\\["\\\]])*")*\])+ `)
	eventANSI       = regexp.MustCompile(`(?:\x1b\[|\x{009b})[0-?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\|$)|\x1b[ -/]*[@-Z\\-_]`)
	eventTextDate   = regexp.MustCompile(`^(?:[0-9]{4}[-/][0-9]{2}[-/][0-9]{2}[T ][0-9]{2}:[0-9]{2}:[0-9]{2}(?:[.,][0-9]+)?(?:Z|[+-][0-9]{2}:?[0-9]{2})?|\[[0-9]{9,12}(?:\.[0-9]+)?\])[ \t]+`)
	eventUnbound    = regexp.MustCompile(`^unbound\[[0-9]+(?::[0-9]+)?\][ \t]+`)
	eventTextLevel  = regexp.MustCompile(`(?i)^\[?(TRACE|DEBUG|INFO|INFORMATION|NOTICE|WARN|WARNING|ERR|ERROR|CRIT|CRITICAL|ALERT|EMERG|EMERGENCY|FATAL|PANIC)(?:\][ \t:\-]*|[ \t:]+|$)`)
	eventUpdater    = regexp.MustCompile(`^(?:DEBUG|INFO|WARNING|ERROR) Update phase=(?:queued|verify|pull|apply|health|rollback|rolled_back|done|failed|manual|ready|rejected)$`)
	eventKnownError = regexp.MustCompile(`(?i)^(?:traceback \(|failed to\b|failure\b|unexpected\b|invalid\b|usage:|сбой\s|ошибка\s|не удалось\s|` +
		`(?:apply|warp route|traffic history unavailable|remove retired bootstrap|обновление DNS):)|\b(?:failed(?:, retrying)?|unavailable|interrupted)$`)
	eventKnownWarning = regexp.MustCompile(`(?i)^(?:TLS fallback|LAN certificate):|\b(?:rollback pending|sync deferred after revocation|manual verification of VPN and DNS required)$`)

	eventCredentials = regexp.MustCompile(`(?i)\b(?:[\w.-]*(?:password|passwd|passphrase|secret|token|key|cookie|credentials?|digest|fingerprint|hash|salt)|` +
		`pwd|psk|authorization|session[_-]?id|csrf)\b["']?\s*[:=]|\b(?:private|public|pre[- ]?shared|api|access) key\s+\S|` +
		`--(?:password|passwd|passphrase|token|secret|api-key)(?:\s|=)|\b(?:basic|bearer)\s+[A-Za-z0-9._~+/-]{4,}=?`)
	eventConfig = regexp.MustCompile(`(?im)(?:^|[\s"'{,])(?:\[(?:interface|peer)\]|` +
		`(?:AWG_\w+|address|allowed_?ips|dns[12]?|endpoint|listen_?port|mtu|persistent_?keep_?alive|j(?:c|min|max)|[shir][1-5]|rekey\w+|rejectafter\w+|` +
		`maxhandshakeattempts|contentpaddingaddition|headerprotection|randomtrailers|disablecookies|last_config|client_ip|clientid|` +
		`cascade_endpoint|hostName|subnet_address|subnet_cidr|config)["']?\s*[:=])`)
	eventSecretValue = regexp.MustCompile(`(?im)\bvpn://|\b[a-z][a-z0-9+.-]*://[^/\s@]+@|-----BEGIN [A-Z ]*PRIVATE KEY-----|` +
		`\$(?:argon2(?:id|i|d)|[1256]|2[abxy]|scrypt|y)\$|\b[0-9a-f]{32,}\b|\beyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+\b|` +
		`[A-Za-z0-9+/]{43}=|^[ \t]*(?:[A-Za-z0-9_-]{32}|[A-Za-z0-9+/]{60,}={0,2})[ \t]*$`)
	eventURIQuery = regexp.MustCompile(`(?i)((?:https?://[^\s?"'<>]+|/[^\s?"'<>]*)\?)[^\s"'<>]+`)
)

func parseEvent(packet []byte, now time.Time) (eventRecord, bool) {
	priority, body, ok := strings.Cut(string(packet), ">1 ")
	if !ok || len(priority) < 2 || len(priority) > 4 || priority[0] != '<' || (len(priority) > 2 && priority[1] == '0') {
		return eventRecord{}, false
	}
	pri, err := strconv.ParseUint(priority[1:], 10, 8)
	if err != nil || pri > 191 {
		return eventRecord{}, false
	}
	fields := strings.SplitN(body, " ", 6)
	if len(fields) != 6 {
		return eventRecord{}, false
	}
	for i, limit := range [...]int{32, 255, 48, 128, 32} {
		if len(fields[i]) == 0 || len(fields[i]) > limit || strings.ContainsFunc(fields[i], func(r rune) bool { return r < '!' || r > '~' }) {
			return eventRecord{}, false
		}
	}
	service, tagged := strings.CutPrefix(fields[2], eventTagPrefix)
	if !tagged || !slices.Contains(eventServices, service) || (fields[4] != "-" && fields[4] != fields[2]) {
		return eventRecord{}, false
	}
	message, nilSD := strings.CutPrefix(fields[5], "- ")
	if !nilSD {
		end := eventSD.FindStringIndex(fields[5])
		if end == nil {
			return eventRecord{}, false
		}
		message = fields[5][end[1]:]
	}
	// The updater can access Docker and deployment credentials. Store only its fixed phase messages.
	if service == "updater" && !eventUpdater.MatchString(strings.TrimSpace(message)) {
		return eventRecord{}, false
	}
	message, level := eventMessage(message)
	if message == "" {
		return eventRecord{}, false
	}
	severity := pri % 8
	if level == "" {
		level = eventFallbackLevel(severity, message)
	}
	if service == "web" && severity == 6 {
		// Web logs go to stderr. The bootstrap password command writes its secret to stdout.
		message = eventRedacted
	} else {
		message = safeEventMessage(message)
	}
	timestamp := now
	if eventTimestamp.MatchString(fields[0]) {
		if parsed, err := time.Parse(time.RFC3339Nano, fields[0]); err == nil && !parsed.Before(now.Add(-24*time.Hour)) && !parsed.After(now.Add(5*time.Minute)) {
			timestamp = parsed
		}
	}
	return eventRecord{Time: timestamp.UnixMilli(), Service: service, Level: level, Message: message}, true
}

func eventMessage(message string) (string, string) {
	message = cleanEventText(message)
	message = eventTextDate.ReplaceAllString(message, "")
	message = strings.TrimSpace(eventUnbound.ReplaceAllString(message, ""))
	if strings.HasPrefix(message, "{") {
		// Caddy can attach request headers, credentials, durations and URIs to its records.
		// Keep the human-readable fields and discard all ancillary fields.
		var entry struct {
			Level string          `json:"level"`
			Msg   string          `json:"msg"`
			Error json.RawMessage `json:"error"`
		}
		if json.Unmarshal([]byte(message), &entry) != nil {
			return "", ""
		}
		var detail string
		_ = json.Unmarshal(entry.Error, &detail)
		message, detail = cleanEventText(entry.Msg), cleanEventText(detail)
		level := eventLevel(entry.Level)
		if detail != "" {
			if level == "" {
				level = "ERROR"
			}
			if message == "" {
				message = detail
			} else if detail != message {
				message += ": " + detail
			}
		}
		return message, level
	}
	if prefix := eventTextLevel.FindStringSubmatchIndex(message); prefix != nil {
		return strings.TrimSpace(message[prefix[1]:]), eventLevel(message[prefix[2]:prefix[3]])
	}
	return message, ""
}

func cleanEventText(message string) string {
	message = eventANSI.ReplaceAllString(strings.ToValidUTF8(message, ""), "")
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r == '\r' || r == '\n' || r == '\t' {
			return r
		}
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) {
			return -1
		}
		return r
	}, message))
}

func eventLevel(level string) string {
	switch strings.ToUpper(level) {
	case "TRACE", "DEBUG":
		return "DEBUG"
	case "INFO", "INFORMATION", "NOTICE":
		return "INFO"
	case "WARN", "WARNING":
		return "WARNING"
	case "ERR", "ERROR", "CRIT", "CRITICAL", "ALERT", "EMERG", "EMERGENCY", "FATAL", "PANIC":
		return "ERROR"
	}
	return ""
}

func eventFallbackLevel(severity uint64, message string) string {
	switch {
	case severity <= 2 || eventKnownError.MatchString(message):
		return "ERROR"
	case severity == 4 || eventKnownWarning.MatchString(message):
		return "WARNING"
	case severity == 7:
		return "DEBUG"
	default:
		// Docker assigns ERR to every stderr line, including Go's default logger.
		return "INFO"
	}
}

func safeEventMessage(message string) string {
	decoded, err := url.PathUnescape(message)
	if err != nil {
		decoded = message
	}
	if eventCredentials.MatchString(message) || eventConfig.MatchString(message) || eventSecretValue.MatchString(message) ||
		(decoded != message && (eventCredentials.MatchString(decoded) || eventConfig.MatchString(decoded) || eventSecretValue.MatchString(decoded))) {
		return eventRedacted
	}
	message = eventURIQuery.ReplaceAllString(message, `${1}`+eventRedacted)
	message = strings.Join(strings.Fields(message), " ")
	if len(message) > eventMaxMessage {
		end := eventMaxMessage
		for !utf8.RuneStart(message[end]) {
			end--
		}
		message = message[:end]
	}
	return message
}
