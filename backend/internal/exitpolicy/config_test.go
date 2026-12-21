package exitpolicy

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"trading-systemv1/internal/model"
)

func TestShippedConfigFileMatchesDefaults(t *testing.T) {
	c, err := LoadConfig("../../config/exitpolicy.json")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(c, DefaultConfig()) {
		t.Fatalf("config/exitpolicy.json drifted from DefaultConfig:\n%+v\n%+v", c, DefaultConfig())
	}
}

func TestLoadConfigOverlaysFields(t *testing.T) {
	path := filepath.Join(t.TempDir(), "p.json")
	body := `{"strategies":{"PAPER_A":{"mode":"act","theta":{"max_flat_min":45}},"OTHER":{"mode":"shadow"}}}`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	a := c.Strategies["PAPER_A"]
	if a.Mode != ModeAct || a.Theta.MaxFlatMin != 45 || a.Theta.DecayPctOfGain != 25 {
		t.Fatalf("overlay lost defaults: %+v", a)
	}
	if g := c.Strategies["OTHER"]; g.Mode != ModeShadow || g.Theta != DefaultThetaConfig() {
		t.Fatalf("new strategy must start from default theta: %+v", g)
	}
}

func TestLoadConfigRejectsBadInput(t *testing.T) {
	for name, body := range map[string]string{
		"bad mode":     `{"strategies":{"PAPER_A":{"mode":"live"}}}`,
		"real order":   `{"strategies":{"` + model.RealOrderStrategy + `":{"mode":"act"}}}`,
		"zero confirm": `{"strategies":{"PAPER_A":{"theta":{"confirm_min":0}}}}`,
		"bad json":     `{`,
		"no max flat":  `{"strategies":{"PAPER_A":{"theta":{"max_flat_min":0}}}}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "p.json")
			if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := LoadConfig(path); err == nil {
				t.Fatal("want error")
			}
		})
	}
}

func TestPlanFor(t *testing.T) {
	c := Config{Strategies: map[string]StrategyConfig{
		"PAPER_A": {Mode: ModeAct, Theta: DefaultThetaConfig()},
	}}
	if p, ok := c.PlanFor("PAPER_A"); !ok || p.Mode != ModeAct || len(p.Rules) != 1 {
		t.Fatalf("plan %+v ok=%v", p, ok)
	}
	if _, ok := c.PlanFor("OTHER"); ok {
		t.Fatal("unlisted strategy must have no plan")
	}
	c.Strategies[model.RealOrderStrategy] = StrategyConfig{Mode: ModeAct, Theta: DefaultThetaConfig()}
	if p, ok := c.PlanFor(model.RealOrderStrategy); ok && p.Mode == ModeAct {
		t.Fatal("real-order strategy must never act")
	}
}
