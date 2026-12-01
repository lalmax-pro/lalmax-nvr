package otaupdate

import (
	"context"
	"strings"
	"testing"
)

func TestSystemdBootGateRequiresCurrentProtectedCommands(t *testing.T) {
	cfg := LinuxConfig{
		Unit: "nvr.service", RecoveryUnit: "recovery.service",
		settingsPath: "/etc/nvr/updater.json", updaterProgram: "/opt/nvr/updater",
	}
	service := NewLinuxService(cfg)
	requires := "recovery.service"
	reload := "no"
	appFlags := `["privileged"]`
	conditions := `[]`
	action := "recover"
	service.run = func(_ context.Context, args ...string) ([]byte, error) {
		fixture := "FragmentPath=/etc/passwd\nDropInPaths=\nNeedDaemonReload=" + reload + "\n"
		if args[len(args)-1] == cfg.Unit {
			return []byte(fixture + "Requires=" + requires + "\nAfter=recovery.service\n"), nil
		}
		return []byte(fixture + "LoadState=loaded\nActiveState=active\nBefore=nvr.service\nType=oneshot\nUser=root\nRemainAfterExit=yes\nAsserts=\nConditions=\n"), nil
	}
	service.bus = func(_ context.Context, args ...string) ([]byte, error) {
		switch args[0] {
		case "call":
			return []byte(`{"type":"o","data":["/org/freedesktop/systemd1/unit/mock"]}`), nil
		case "get-property":
			if args[len(args)-1] == "Asserts" {
				return []byte(`{"type":"a(sbbsi)","data":` + conditions + `}` + "\n" + `{"type":"a(sbbsi)","data":[]}`), nil
			}
			cmd, flags := action, "[]"
			if args[len(args)-1] == "ExecStartPreEx" {
				cmd, flags = "check-start", appFlags
			}
			return []byte(`{"type":"a(sasasttttuii)","data":[["/opt/nvr/updater",["/opt/nvr/updater","` +
				cmd + `","--config","/etc/nvr/updater.json"],` + flags + `,0,0,0,0,0,0,0]]}`), nil
		default:
			t.Fatalf("unexpected busctl command: %q", args)
			return nil, nil
		}
	}
	ctx := context.Background()
	if err := service.verifyInstallUnits(ctx); err != nil {
		t.Fatal(err)
	}
	requires = "another.service"
	if err := service.verifyInstallUnits(ctx); err == nil || !strings.Contains(err.Error(), "require") {
		t.Fatalf("missing boot dependency accepted: %v", err)
	}
	requires = "recovery.service"
	reload = "yes"
	if err := service.verifyInstallUnits(ctx); err == nil || !strings.Contains(err.Error(), "reload") {
		t.Fatalf("stale loaded unit accepted: %v", err)
	}
	reload = "no"
	for _, flags := range []string{`[]`, `["privileged","ignore-failure"]`, `["privileged","via-shell"]`} {
		appFlags = flags
		if err := service.verifyInstallUnits(ctx); err == nil || !strings.Contains(err.Error(), "check-start") {
			t.Fatalf("unsafe startup command accepted with %s: %v", flags, err)
		}
	}
	appFlags = `["privileged"]`
	conditions = `[["ConditionPathExists",false,false,"/something",1]]`
	if err := service.verifyInstallUnits(ctx); err == nil || !strings.Contains(err.Error(), "conditional") {
		t.Fatalf("conditional recovery command accepted: %v", err)
	}
	conditions = `[]`
	action = "version"
	if err := service.verifyInstallUnits(ctx); err == nil || !strings.Contains(err.Error(), "recover command") {
		t.Fatalf("missing recovery command accepted: %v", err)
	}
}

func TestSystemdCommandMetadataParserRejectsMalformedArray(t *testing.T) {
	for _, value := range []string{
		`{"type":"as","data":[]}`,
		`{"type":"a(sasasttttuii)","data":[["/x"]]}`,
		`{"type":"a(sasasttttuii)","data":[["/x","wrong",[],0,0,0,0,0,0,0]]}`,
	} {
		if _, err := decodeUnitCommands([]byte(value)); err == nil {
			t.Fatalf("bad D-Bus command data: %s", value)
		}
	}
}
