package app

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// madeHere marks files that schedule may replace.
const madeHere = "# Made by gc-backup schedule. Changes will be lost.\n"

var (
	clockTime = regexp.MustCompile("^([01][0-9]|2[0-3]):[0-5][0-9]$")
	zoneName  = regexp.MustCompile("^[A-Za-z0-9_+/-]{1,64}$")
	// vouchName limits what goes into a file name.
	vouchName = regexp.MustCompile("^[A-Za-z0-9_-]{1,128}$")
)

type unit struct{ name, text string }

// schedule writes systemd user units. It never turns them on: that is a step the
// owner takes, after reading them.
func (a *App) schedule(config, vouchConfig, folder, at, zone string) int {
	if (config == "") == (vouchConfig == "") {
		return a.fail(Usage, errors.New("either --config or --vouch-config is needed, not both"))
	}
	if !filepath.IsAbs(folder) {
		return a.fail(Usage, errors.New("--folder must be a full path"))
	}
	program, err := os.Executable()
	if err != nil {
		return a.fail(Problem, err)
	}
	var units []unit
	if config != "" {
		c, err := loadConfig(config)
		if err != nil {
			return a.fail(Usage, err)
		}
		units, err = jobUnits(c, program, config, at, zone)
		if err != nil {
			return a.fail(Usage, err)
		}
	} else {
		c, err := loadVouchConfig(vouchConfig)
		if err != nil {
			return a.fail(Usage, err)
		}
		if at != "" || zone != "" {
			return a.fail(Usage, errors.New("vouch runs all the time and has no --at"))
		}
		units, err = vouchUnits(c, program, vouchConfig)
		if err != nil {
			return a.fail(Usage, err)
		}
	}
	// Look at all of them before changing any.
	for _, u := range units {
		old, err := os.ReadFile(filepath.Join(folder, u.name))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil || !bytes.HasPrefix(old, []byte(madeHere)) {
			return a.fail(Declined, fmt.Errorf("%s exists and was not made by this command; nothing was changed", u.name))
		}
	}
	for _, u := range units {
		if err := writePrivate(folder, u.name, []byte(u.text)); err != nil {
			return a.fail(Problem, fmt.Errorf("%s could not be written", u.name))
		}
	}
	fmt.Fprintln(a.Out, "Written, but not turned on:")
	var on []string
	for _, u := range units {
		fmt.Fprintln(a.Out, "  "+u.name)
		if strings.Contains(u.text, "\n[Install]\n") {
			on = append(on, u.name)
		}
	}
	fmt.Fprintln(a.Out, "To turn on:")
	fmt.Fprintln(a.Out, "  systemctl --user daemon-reload")
	fmt.Fprintln(a.Out, "  systemctl --user enable --now "+strings.Join(on, " "))
	fmt.Fprintln(a.Out, "Without \"loginctl enable-linger\", they only run while you are logged in.")
	return OK
}

func jobUnits(c Config, program, config, at, zone string) ([]unit, error) {
	if !clockTime.MatchString(at) {
		return nil, errors.New("--at must be a time such as 03:30")
	}
	if zone != "" {
		if _, err := time.LoadLocation(zone); err != nil || !zoneName.MatchString(zone) || zone == "Local" {
			return nil, errors.New("--time-zone must be a name such as America/Chicago")
		}
		zone = " " + zone
	}
	run, err := command(program, "run", "--config", config)
	if err != nil {
		return nil, err
	}
	check, err := command(program, "alert", "--config", config)
	if err != nil {
		return nil, err
	}
	name := "gc-backup-" + c.JobID
	resume, err := command(program, "resume", "--config", config)
	if err != nil {
		return nil, err
	}
	pauses := slices.ContainsFunc(c.parts(), func(p part) bool { return p.pause != nil })
	after, stop := "", 180
	if pauses {
		// Even if the backup was killed. Resuming may take a few tries.
		after, stop = "ExecStopPost=-"+resume+"\n", 900
	}
	if c.Alert != nil {
		// Also after a failure or a kill. The minus sign keeps a failed alert
		// from hiding how the backup itself ended.
		after += "ExecStopPost=-" + check + "\n"
	}
	units := []unit{
		{name + ".service", madeHere + `[Unit]
Description=GoreeCloud Backup, job ` + c.JobID + `

[Service]
Type=oneshot
ExecStart=` + run + `
` + after + fmt.Sprintf("TimeoutStartSec=%d\nTimeoutStopSec=%d\n", len(c.parts())*c.MaxSeconds+900, stop) + `Nice=10
IOSchedulingClass=idle
UMask=0077
NoNewPrivileges=yes
`},
		{name + ".timer", madeHere + `[Unit]
Description=Nightly GoreeCloud Backup, job ` + c.JobID + `

[Timer]
OnCalendar=*-*-* ` + at + ":00" + zone + `
Persistent=true

[Install]
WantedBy=timers.target
`},
	}
	if pauses {
		units = append(units, unit{name + "-resume.service", madeHere + `[Unit]
Description=Start apps again that a GoreeCloud Backup left paused, job ` + c.JobID + `

[Service]
Type=oneshot
ExecStart=` + resume + `
Restart=on-failure
RestartSec=60
UMask=0077
NoNewPrivileges=yes

[Install]
WantedBy=default.target
`})
	}
	if c.Alert == nil {
		return units, nil
	}
	return append(units,
		unit{name + "-check.service", madeHere + `[Unit]
Description=Check GoreeCloud Backup, job ` + c.JobID + `

[Service]
Type=oneshot
ExecStart=` + check + `
TimeoutStartSec=180
UMask=0077
NoNewPrivileges=yes
`},
		unit{name + "-check.timer", madeHere + `[Unit]
Description=Hourly check of GoreeCloud Backup, job ` + c.JobID + `

[Timer]
OnCalendar=hourly
RandomizedDelaySec=300
Persistent=true

[Install]
WantedBy=timers.target
`}), nil
}

func vouchUnits(c vouchConfig, program, config string) ([]unit, error) {
	if !vouchName.MatchString(c.Drive.DestinationID) {
		return nil, errors.New("the drive has no valid name")
	}
	run, err := command(program, "vouch", "--config", config)
	if err != nil {
		return nil, err
	}
	return []unit{{"gc-backup-vouch-" + c.Drive.DestinationID + ".service", madeHere + `[Unit]
Description=Confirm drive ` + c.Drive.DestinationID + ` for GoreeCloud Backup

[Service]
ExecStart=` + run + `
Restart=always
RestartSec=30
UMask=0077
NoNewPrivileges=yes

[Install]
WantedBy=default.target
`}}, nil
}

// command quotes arguments for a unit file. A dollar sign cannot be written
// safely everywhere in one, so it is refused.
func command(arguments ...string) (string, error) {
	var out []string
	for _, x := range arguments {
		if strings.ContainsAny(x, "\"'\\$") || strings.ContainsFunc(x, func(r rune) bool { return r < ' ' || r == 0x7f }) {
			return "", errors.New("a path has a character that cannot be used in a schedule")
		}
		out = append(out, `"`+strings.ReplaceAll(x, "%", "%%")+`"`)
	}
	return strings.Join(out, " "), nil
}
