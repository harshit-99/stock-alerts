package news

import (
	"regexp"
	"strings"

	"stock-alerts/internal/store"
)

// BigWindow is how long a headline counts as big news.
const BigWindow = 24 * 60 * 60 * 1000 // milliseconds

// Phrases for events that usually move a stock. Single words like "CEO" or
// "results" were too noisy on real headlines, so most of these are phrases.
var eventPhrases = []string{
	// Results and guidance
	`(?:Q[1-4]|quarterly|first[- ]quarter|second[- ]quarter|third[- ]quarter|fourth[- ]quarter|full[- ]year|annual) (?:results|earnings|profit|revenue|sales)`,
	`earnings (?:beat|miss|surprise)`,
	`(?:beats|misses|tops|surpasses|trails) (?:estimates|expectations|forecasts|views)`,
	`(?:raises|lifts|boosts|cuts|lowers|slashes|withdraws|reaffirms) (?:its |full[- ]year |annual )?(?:guidance|outlook|forecast)`,
	`profit warning`,
	// Deals
	`acquir(?:e|es|ed|ing)|acquisition|merger|merge[sd]?|buyout|takeover|spin-?off`,
	`(?:buys|sells|acquires|offloads|raises|cuts|trims) (?:a |its )?(?:\d+(?:\.\d+)?% )?stake`,
	// Leadership
	`(?:CEO|CFO|chairman|chief executive|founder) (?:resigns|steps down|to step down|exits|departs|is ousted|ousted|fired|retires|to retire)`,
	`(?:resigns|steps down) as (?:CEO|CFO|chairman|chief executive)`,
	`(?:new|interim) (?:CEO|CFO|chief executive)`,
	`(?:names|appoints) .{0,40}(?:CEO|CFO|chief executive|chairman)`,
	// Regulators and courts
	`SEC|SEBI|FDA|DOJ|FTC|CCI|antitrust|probe|investigation|lawsuit|sues|sued|class action|fined|penalty|raid|subpoena|indicted|settlement|recall(?:s|ed)?`,
	// Analyst rating changes, not product "upgrades"
	`(?:upgrade[sd]?|downgrade[sd]?)\b.{0,40}\b(?:to|at|by) (?:a )?(?:strong buy|buy|sell|hold|outperform|underperform|overweight|underweight|neutral|equal[- ]weight|market perform|sector perform|peer perform|positive|negative)`,
	`(?:upgraded|downgraded) (?:at|by) `,
	`analysts? (?:upgrade|downgrade)`,
	// Capital actions
	`buyback|share repurchase|dividend|stock split|bonus issue|rights issue|QIP|delist(?:s|ed|ing)?|IPO`,
	// Trouble
	`bankruptcy|chapter 11|default(?:s|ed)?|layoffs?|job cuts|cuts [\d,]+ jobs|fraud|hack(?:ed)?|breach|outage|cyberattack|data leak`,
	// Big moves
	`plunge[sd]?|soar(?:s|ed)?|surge[sd]?|tumble[sd]?|crash(?:es|ed)?|skyrocket(?:s|ed)?|nosedive[sd]?`,
	// Indian order books and deals
	`order win|bags? .{0,20}orders?|wins? .{0,20}(?:order|contract)|block deal|bulk deal|pledge`,
}

var (
	eventRE = regexp.MustCompile(`(?i)\b(?:` + strings.Join(eventPhrases, "|") + `)\b`)
	// Analyst headlines name the company after the action ("upgrades X").
	analystRE = regexp.MustCompile(`(?i)^(?:upgrade|downgrade|analyst)`)
	// Opinion pieces, listicles, comparisons and roundups.
	skipRE   = regexp.MustCompile(`(?i)\?|^\s*(?:should|why|how|is|are|can|could|will|would|what|which|here'?s|here is|\d+)\b|\bvs\b|\bversus\b|opinion|rating (?:upgrade|downgrade)|\b(?:could|may|might) (?:be|become)\b|\bif you\b|wall street wrap|stocks to (?:buy|watch)|\btop \d+|morning brief|market (?:wrap|update|recap)`)
	tickerRE = regexp.MustCompile(`\b[A-Z]{2,5}\b`)
)

// Capitalised words that aren't tickers, for spotting multi-stock roundups.
var notTickers = map[string]bool{
	"CEO": true, "CFO": true, "AI": true, "US": true, "USA": true, "SEC": true, "FDA": true, "DOJ": true, "FTC": true,
	"IPO": true, "EPS": true, "ETF": true, "UK": true, "EU": true, "NYSE": true, "GPU": true, "GPUS": true, "LLC": true,
	"INC": true, "THE": true, "AND": true, "FOR": true, "NEW": true, "CNBC": true, "IT": true, "TV": true, "EV": true,
	"EVS": true, "CCI": true, "SEBI": true, "QIP": true, "CEOS": true,
}

// IsBig reports whether a headline describes a major event for this company:
// it names an event, the company is its subject (mentioned before the event,
// or named in an analyst upgrade/downgrade), and it isn't an opinion piece
// or a roundup of many stocks.
func IsBig(headline string, in store.Instrument) bool {
	if skipRE.MatchString(headline) || isRoundup(headline) {
		return false
	}
	first := -1
	for _, p := range mentionPatterns(in) {
		if loc := p.FindStringIndex(headline); loc != nil && (first < 0 || loc[0] < first) {
			first = loc[0]
		}
	}
	if first < 0 {
		return false
	}
	for _, loc := range eventRE.FindAllStringIndex(headline, -1) {
		if first < loc[0] || analystRE.MatchString(headline[loc[0]:loc[1]]) {
			return true
		}
	}
	return false
}

func isRoundup(headline string) bool {
	seen := map[string]bool{}
	for _, t := range tickerRE.FindAllString(headline, -1) {
		if !notTickers[t] {
			seen[t] = true
		}
	}
	return len(seen) >= 4
}

// mentionPatterns match the ticker (exact case, so "NOW" doesn't match
// "now") and the first word of the company name (any case, so "Meta"
// matches for META).
func mentionPatterns(in store.Instrument) []*regexp.Regexp {
	out := []*regexp.Regexp{regexp.MustCompile(`\b` + regexp.QuoteMeta(in.Symbol) + `\b`)}
	if kw := nameKeyword(in.Name); kw != "" {
		out = append(out, regexp.MustCompile(`(?i)\b`+regexp.QuoteMeta(kw)+`\b`))
	}
	return out
}
