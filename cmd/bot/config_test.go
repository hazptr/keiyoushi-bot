package main

import (
	"strings"
	"testing"
	"time"

	"github.com/hazptr/keiyoushi-bot/internal/antispam"
)

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func base() map[string]string {
	return map[string]string{
		"DISCORD_TOKEN": "t",
		"GUILD_ID":      "349436576037732353",
		"DATABASE_URL":  "postgres://x",
	}
}

func TestLoadConfigDefaults(t *testing.T) {
	t.Parallel()
	c, err := LoadConfig(env(base()))
	if err != nil {
		t.Fatal(err)
	}
	if !c.Shadow {
		t.Error("shadow mode must default on")
	}
	if c.HoneypotAction != antispam.ActionBan || c.HoneypotDeleteSpan != time.Hour {
		t.Errorf("honeypot defaults: %v %v", c.HoneypotAction, c.HoneypotDeleteSpan)
	}
	if c.DupChannels != 3 || c.DupWindow != 30*time.Second || c.CacheTTL != 7*24*time.Hour {
		t.Errorf("defaults: %+v", c)
	}
}

func TestLoadConfigLogChannelFallback(t *testing.T) {
	t.Parallel()
	m := base()
	m["LOG_CHANNEL_ID"] = "1"
	m["LOG_CHANNEL_MOD"] = "2"
	m["STAFF_ROLE_IDS"] = "10, 11"
	m["SHADOW_MODE"] = "false"
	c, err := LoadConfig(env(m))
	if err != nil {
		t.Fatal(err)
	}
	if c.Logs.Messages != 1 || c.Logs.Members != 1 || c.Logs.MemberUpdates != 1 || c.Logs.Mod != 2 {
		t.Errorf("logs: %+v", c.Logs)
	}
	if len(c.StaffRoles) != 2 || c.Shadow {
		t.Errorf("staff %v shadow %v", c.StaffRoles, c.Shadow)
	}
}

func TestLoadConfigErrors(t *testing.T) {
	t.Parallel()
	m := base()
	delete(m, "DISCORD_TOKEN")
	m["GUILD_ID"] = "abc"
	m["HONEYPOT_ACTION"] = "kick"
	m["DUPLICATE_TIMEOUT"] = "999h"
	_, err := LoadConfig(env(m))
	if err == nil {
		t.Fatal("want errors")
	}
	for _, want := range []string{"DISCORD_TOKEN", "GUILD_ID", "HONEYPOT_ACTION", "DUPLICATE_TIMEOUT"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not mention %s: %v", want, err)
		}
	}
}
