package main

import (
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/AdguardTeam/urlfilter"
	"github.com/AdguardTeam/urlfilter/filterlist"
	"github.com/AdguardTeam/urlfilter/rules"
)

const (
	adguardURL = "https://adguardteam.github.io/HostlistsRegistry/assets/filter_1.txt"
	stevenURL  = "https://raw.githubusercontent.com/StevenBlack/hosts/master/hosts"

	maxSourceBytes = 32 << 20
	maxTotalBytes  = 64 << 20
	maxRules       = 650_000
)

func defaults() []source {
	return []source{
		{ID: "adguard", Name: "AdGuard DNS Filter", URL: adguardURL, Enabled: true},
		{ID: "stevenblack", Name: "StevenBlack", URL: stevenURL, Enabled: true},
	}
}

// Use the same parser and rule types as urlfilter.NewDNSEngine. A network
// pattern need not be an entire domain or even contain an anchor. Rewrites
// require separate answer synthesis and are not blocking rules.
func dnsRule(line string) bool {
	r, err := rules.NewRule(line, 1)
	if err != nil {
		return false
	}
	switch r := r.(type) {
	case *rules.HostRule:
		return true
	case *rules.NetworkRule:
		return r.IsHostLevelNetworkRule() && r.DNSRewrite == nil
	default:
		return false
	}
}

// Normalize hosts and bare domains to exact hosts records. AdGuard rules
// retain their syntax and are indexed together, so exceptions, $important
// and $badfilter work across list boundaries.
func normalize(body, origin string) (string, int, error) {
	if len(body) == 0 || len(body) > maxSourceBytes || !utf8.ValidString(body) {
		return "", 0, errors.New("нужен непустой список UTF-8 размером до 32 МиБ")
	}
	for i := range len(body) {
		b := body[i]
		if b == 127 || (b < 32 && b != '\t' && b != '\r' && b != '\n') {
			return "", 0, errors.New("список содержит управляющие символы")
		}
	}
	var out strings.Builder
	var seen map[string]bool
	if origin == stevenURL {
		seen = make(map[string]bool)
	}
	body = strings.TrimPrefix(body, "\ufeff")
	title, declared := false, -1
	for i, raw := range strings.SplitN(body, "\n", 21) {
		if i >= 20 {
			break
		}
		line := strings.TrimSpace(raw)
		if origin == stevenURL {
			title = title || line == "# Title: StevenBlack/hosts"
			if n, ok := strings.CutPrefix(line, "# Number of unique domains: "); ok {
				declared, _ = strconv.Atoi(strings.ReplaceAll(n, ",", ""))
			}
		} else {
			title = title || line == "! Title: AdGuard DNS filter"
		}
	}
	if (origin == stevenURL || origin == adguardURL) && !title {
		return "", 0, errors.New("неверный заголовок встроенного списка")
	}
	adguard := title && origin != stevenURL
	count, number := 0, 0
	for raw := range strings.SplitSeq(body, "\n") {
		number++
		line := strings.TrimSpace(raw)
		if len(line) > 8192 || strings.Contains(line, "\r") {
			return "", 0, fmt.Errorf("некорректная строка %d", number)
		}
		if line == "" || strings.HasPrefix(line, "!") || strings.HasPrefix(line, "#") ||
			strings.HasPrefix(line, "[Adblock") {
			continue
		}
		if count >= maxRules || out.Len() >= maxSourceBytes {
			return "", 0, errors.New("слишком большой список")
		}
		pattern := strings.TrimPrefix(line, "@@")
		if pattern == "" || strings.HasPrefix(pattern, "<") {
			return "", 0, fmt.Errorf("некорректная строка %d", number)
		}
		// The official feed and copies uploaded by users contain partial
		// patterns such as ".3.n.2.1.l50.js" and "-ad123-". Do not infer
		// their meaning from punctuation. Count only rules the DNS engine uses.
		if adguard {
			if strings.IndexFunc(pattern, unicode.IsSpace) >= 0 {
				return "", 0, fmt.Errorf("некорректная строка AdGuard %d", number)
			}
			if dnsRule(line) {
				out.WriteString(line)
				out.WriteByte('\n')
				count++
			}
			continue
		}

		plain, _, _ := strings.Cut(line, "#")
		parts := strings.Fields(plain)
		if len(parts) == 0 {
			continue
		}
		if ip, err := netip.ParseAddr(parts[0]); err == nil {
			if len(parts) < 2 {
				return "", 0, fmt.Errorf("нет имени в строке %d hosts", number)
			}
			if origin == stevenURL && ip.String() != "0.0.0.0" {
				if count != 0 {
					return "", 0, fmt.Errorf("неверный адрес StevenBlack в строке %d", number)
				}
				continue
			}
			for _, field := range parts[1:] {
				host := canonical(field)
				if host == "0.0.0.0" || host == "localhost" || host == "localhost.localdomain" ||
					host == "ip6-localhost" || host == "ip6-loopback" {
					continue
				}
				if !validName(host) {
					return "", 0, fmt.Errorf("неверное имя hosts в строке %d", number)
				}
				if seen != nil {
					if seen[host] {
						continue
					}
					seen[host] = true
				}
				out.WriteString("0.0.0.0 " + host + "\n")
				count++
			}
			continue
		}
		if origin == stevenURL {
			return "", 0, fmt.Errorf("ожидалась запись hosts в строке %d", number)
		}
		if strings.Contains(line, "##") || strings.Contains(line, "#@#") {
			continue
		}
		if host := canonical(plain); strings.Contains(host, ".") && validName(host) {
			out.WriteString("0.0.0.0 " + host + "\n")
			count++
			continue
		}
		// Avoid treating arbitrary HTML or an error document as substring
		// filters. Non-anchored wildcards and regexps are valid DNS syntax.
		fragment := strings.HasPrefix(pattern, ".") || strings.HasPrefix(pattern, "-") ||
			strings.HasSuffix(pattern, "-") || strings.HasPrefix(line, "@@")
		if strings.ContainsAny(line, "<>") || strings.IndexFunc(pattern, unicode.IsSpace) >= 0 ||
			(!fragment && !strings.ContainsAny(pattern, "|^*/$")) {
			return "", 0, fmt.Errorf("неизвестный формат в строке %d", number)
		}
		if !dnsRule(line) {
			return "", 0, fmt.Errorf("неподдерживаемое правило DNS в строке %d", number)
		}
		out.WriteString(line)
		out.WriteByte('\n')
		count++
	}
	if count == 0 || count > maxRules || out.Len() > maxSourceBytes {
		return "", 0, errors.New("пустой или слишком большой список DNS")
	}
	if origin == stevenURL && declared != count {
		return "", 0, errors.New("число доменов StevenBlack не совпадает с заголовком")
	}
	return out.String(), count, nil
}

func compileLists(lists []source) (*urlfilter.DNSEngine, error) {
	var inputs []filterlist.Interface
	total, count := 0, 0
	for i, list := range lists {
		total += len(list.body)
		count += list.Count
		if total > maxTotalBytes || count > maxRules {
			return nil, errors.New("суммарный лимит фильтров — 64 МиБ и 650 000 правил")
		}
		if !list.Enabled || list.body == "" {
			continue
		}
		inputs = append(inputs, filterlist.NewString(&filterlist.StringConfig{
			RulesText: list.body, ID: rules.ListID(i + 1), IgnoreCosmetic: true,
		}))
	}
	if len(inputs) == 0 {
		return nil, nil
	}
	storage, err := filterlist.NewRuleStorage(inputs)
	if err != nil {
		return nil, errors.New("не удалось подготовить списки DNS")
	}
	engine := urlfilter.NewDNSEngine(storage)
	if engine.RulesCount == 0 {
		return nil, errors.New("в списках нет применимых правил DNS")
	}
	return engine, nil
}

func (s *snapshot) match(host string, kind uint16, client netip.Addr) (bool, string) {
	if s.engine == nil {
		return false, ""
	}
	res, matched := s.engine.MatchRequest(&urlfilter.DNSRequest{
		Hostname: host, DNSType: rules.RRType(kind), ClientIP: client,
	})
	if !matched {
		return false, ""
	}
	if r := res.NetworkRule; r != nil {
		return !r.Whitelist, s.cfg.Lists[int(r.GetFilterListID())-1].Name
	}
	if len(res.HostRulesV4) > 0 {
		return true, s.cfg.Lists[int(res.HostRulesV4[0].GetFilterListID())-1].Name
	}
	if len(res.HostRulesV6) > 0 {
		return true, s.cfg.Lists[int(res.HostRulesV6[0].GetFilterListID())-1].Name
	}
	return false, ""
}
