package config

import (
	"cmp"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"
)

type Account struct {
	ID          int64     `json:"id"`
	Alias       string    `json:"alias"`
	Color       string    `json:"color"`
	Username    string    `json:"username"`
	DisplayName string    `json:"display_name"`
	PhoneMasked string    `json:"phone_masked"`
	Enabled     bool      `json:"enabled"`
	SyncPaused  bool      `json:"sync_paused"`
	Order       int       `json:"order"`
	CreatedAt   time.Time `json:"created_at"`
}

func (a Account) Matches(selector string) bool {
	sel := strings.TrimSpace(selector)
	// Reserve decimal selectors for stable IDs even when someone has
	// given another account a numeric alias.
	if _, err := strconv.ParseInt(sel, 10, 64); err == nil {
		return sel == strconv.FormatInt(a.ID, 10)
	}
	if strings.HasPrefix(sel, "@") {
		return a.Username != "" && strings.EqualFold(sel[1:], a.Username)
	}
	return sel != "" && (strings.EqualFold(sel, a.Alias) || strings.EqualFold(sel, a.Username))
}

func validateAccounts(list []Account, limit int) error {
	if limit < 0 {
		return errors.New("config: negative max_accounts")
	}
	ids := map[int64]bool{}
	for _, a := range list {
		if a.ID <= 0 || ids[a.ID] {
			return errors.New("config: invalid or duplicate account id")
		}
		ids[a.ID] = true
	}
	return nil
}

func (c *Config) Accounts() []Account {
	c.mu.Lock()
	defer c.mu.Unlock()
	list := slices.Clone(c.f.Accounts)
	slices.SortStableFunc(list, func(a, b Account) int { return cmp.Compare(a.Order, b.Order) })
	return list
}

func (c *Config) MaxAccounts() int { c.mu.Lock(); defer c.mu.Unlock(); return c.f.MaxAccounts }
func (c *Config) SetAccounts(list []Account) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err := validateAccounts(list, c.f.MaxAccounts); err != nil {
		return err
	}
	return c.setLocked(func(f *file) { f.Accounts = slices.Clone(list) })
}
