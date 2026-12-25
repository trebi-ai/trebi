package config

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/trebi-ai/trebi/internal/platform"
)

// UserConfig is what setup learns about the person.
type UserConfig struct {
	Name      string   `yaml:"name,omitempty" json:"name,omitempty"`
	TimeZone  string   `yaml:"timezone,omitempty" json:"timezone,omitempty"`
	Interests []string `yaml:"interests,omitempty" json:"interests,omitempty"`
}

// OwnerName is user.name of the config on disk, or "".
func OwnerName() string {
	c, err := Load()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(c.User.Name)
}

// UserInterests are the valid user.interests ids. The UI owns the labels.
var UserInterests = []string{"email", "reports", "code", "research", "sales", "watch"} //nolint:gochecknoglobals // fixed list of ids

const userNameMax = 80

// TimeZoneOrLocal is user.timezone, or the zone of this machine, or "".
func (u UserConfig) TimeZoneOrLocal() string {
	return cmp.Or(u.TimeZone, platform.LocalTimeZone())
}

func (u *UserConfig) setName(name string) error {
	if n := len([]rune(name)); n > userNameMax {
		return fmt.Errorf("user.name: %d characters, at most %d", n, userNameMax)
	}
	u.Name = name
	return nil
}

func (u *UserConfig) setTimeZone(tz string) error {
	if _, err := time.LoadLocation(tz); err != nil { // "" is UTC, so an unset is valid
		return fmt.Errorf("user.timezone: %q is not an IANA time zone, for example Europe/Berlin", tz)
	}
	u.TimeZone = tz
	return nil
}

func (u *UserConfig) setInterests(value string) error {
	list, err := parseList("user.interests", value)
	if err != nil {
		return err
	}
	for _, v := range list {
		if !slices.Contains(UserInterests, v) {
			return fmt.Errorf("user.interests: %q is not one of %s", v, strings.Join(UserInterests, ", "))
		}
	}
	u.Interests = list
	return nil
}
