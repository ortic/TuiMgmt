package fail2ban

// AgentsJail bans AI attack frameworks that say who they are.
const AgentsJail = "tuimgmt-agents"

// AgentsPath is the filter of AgentsJail.
const AgentsPath = "/etc/fail2ban/filter.d/" + AgentsJail + ".conf"

// The names are from github.com/ThreatDefence/agentic-attack-detections;
// norma/0.4 is built into the library ARTEX fetches pages with. Only the user
// agent counts, not the paths they probe: one request is enough for a ban, and
// any web page can make its visitors request a path, but not with another user
// agent. "artex" must be a word followed by what the tools put there, since
// companies have that name too.
const agentsFilter = header + `
[Definition]

failregex = ^<HOST> - \S+ \[\] "[^"]*" \d+ \d+ "[^"]*" "(?i:<artex>|<forks>|norma/0\.4)"

ignoreregex =

datepattern = ^[^\[]*\[({DATE})
              {^LN-BEG}

[Init]

artex = (?:[^"]*[^a-z0-9"])?artex(?:-|/|\)|verify/|(?="))[^"]*
forks = [^"]*(?:antifox-(?:enrich|selfupdate)|scopeweaver|spa-api-recon|reconprobe/)[^"]*
`
