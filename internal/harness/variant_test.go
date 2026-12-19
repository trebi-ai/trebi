package harness

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	config "github.com/trebi-ai/trebi/internal/config"
	"github.com/trebi-ai/trebi/internal/home"
	"github.com/trebi-ai/trebi/internal/hometest"
	"github.com/trebi-ai/trebi/internal/secrets"
	"github.com/trebi-ai/trebi/internal/store"
)

// zaiServiceJSON is the service of the Z.ai fixture in a patch body.
const zaiServiceJSON = `{"label":"Z.ai","address":"https://api.z.ai/api/v1","model":"glm-5.4"}`

func TestServiceKeyEnv(t *testing.T) {
	t.Parallel()
	for base, want := range map[string]string{
		"codex": "CODEX_SERVICE_KEY", "opencode": "OPENCODE_SERVICE_KEY", "pi": "PI_SERVICE_KEY", "omp": "OMP_SERVICE_KEY",
		"claude": "", "grok": "", "": "",
	} {
		if got := ServiceKeyEnv(base); got != want {
			t.Errorf("ServiceKeyEnv(%q) = %q, want %q", base, got, want)
		}
	}
}

func TestSignInPerBase(t *testing.T) {
	t.Setenv("CODEX_HOME", t.TempDir()) // no machine setup of codex
	on := true
	service := &config.HarnessService{ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}
	cfg := &config.Config{Tools: config.ToolsConfig{
		Claude:   &config.ToolPin{Enabled: &on},
		Codex:    &config.ToolPin{Enabled: &on},
		OpenCode: &config.ToolPin{Enabled: &on},
		Pi:       &config.ToolPin{Enabled: &on},
		OMP:      &config.ToolPin{Enabled: &on},
		Variants: map[string]*config.ToolPin{
			"claude-zai":   {Base: "claude", Env: map[string]string{"ANTHROPIC_BASE_URL": "https://api.z.ai/api/anthropic"}},
			"claude-token": {Base: "claude", Env: map[string]string{"CLAUDE_CODE_OAUTH_TOKEN": "secret:t"}},
			"claude-own":   {Base: "claude", Auth: AuthModeSeparate},
			"claude-plain": {Base: "claude"},
			"codex-zai":    {Base: "codex", Service: service},
			"codex-key":    {Base: "codex", Env: map[string]string{"OPENAI_API_KEY": "secret:k"}},
			"codex-own":    {Base: "codex", Auth: AuthModeSeparate},
			"codex-plain":  {Base: "codex"},
			"oc-zai":       {Base: "opencode", Service: service},
			"oc-own":       {Base: "opencode", Auth: AuthModeSeparate},
			"pi-key":       {Base: "pi", Env: map[string]string{"OPENROUTER_API_KEY": "secret:k"}},
			"pi-own":       {Base: "pi", Auth: AuthModeSeparate},
			"omp-zai":      {Base: "omp", Service: service},
		},
	}}
	for name, want := range map[string]string{
		"claude": SignInExisting, "claude-zai": SignInService, "claude-token": SignInToken,
		"claude-own": SignInOwn, "claude-plain": SignInExisting,
		"codex": SignInExisting, "codex-zai": SignInService, "codex-key": SignInKey,
		"codex-own": SignInOwn, "codex-plain": SignInExisting,
		"opencode": SignInExisting, "oc-zai": SignInService, "oc-own": SignInOwn,
		"pi": SignInExisting, "pi-key": SignInKey, "pi-own": SignInOwn,
		"omp": SignInExisting, "omp-zai": SignInService,
		"grok": "", "opencode2": "", "nope": "",
	} {
		if got := SignIn(cfg, name); got != want {
			t.Errorf("SignIn(%s) = %q, want %q", name, got, want)
		}
	}

	// The machine setup is the sign-in of the base codex in shared mode.
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	write(t, filepath.Join(codexHome, "config.toml"), zaiServiceTOML)
	if got := SignIn(cfg, "codex"); got != SignInService {
		t.Fatalf("the base codex on a machine setup: %q", got)
	}
	cfg.Tools.Codex.Auth = AuthModeSeparate
	if got := SignIn(cfg, "codex"); got != SignInOwn {
		t.Fatalf("a separate codex on a machine setup: %q", got)
	}
	// A codex variant with a shared login runs in the user folder: it speaks
	// to the service of the machine setup.
	cfg.Tools.Codex.Auth = ""
	cfg.Tools.Codex.Env = map[string]string{"OPENAI_API_KEY": "secret:k"}
	if got := SignIn(cfg, "codex-plain"); got != SignInService {
		t.Fatalf("a shared codex variant on a machine setup: %q", got)
	}
	// With no machine setup, a variant takes the env of its base.
	t.Setenv("CODEX_HOME", t.TempDir())
	if got := SignIn(cfg, "codex-plain"); got != SignInKey {
		t.Fatalf("a variant with the key of its base: %q", got)
	}
}

func TestCheckEnvKeyPerBase(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ base, key string }{
		{"", "TREBI_RUN_ID"}, {"codex", "TREBI_X"}, {"claude", "TREBI_X"},
		{"claude", "CLAUDE_CONFIG_DIR"}, {"claude", "CLAUDE_SECURESTORAGE_CONFIG_DIR"},
		{"codex", "CODEX_HOME"},
		{"opencode", "OPENCODE_CONFIG"}, {"opencode", "OPENCODE_CONFIG_DIR"},
		{"opencode", "XDG_DATA_HOME"}, {"opencode", "OPENCODE_DISABLE_AUTOUPDATE"},
		{"pi", "PI_CODING_AGENT_DIR"}, {"omp", "PI_CODING_AGENT_DIR"},
		{"codex", "bad-key"}, {"codex", ""}, {"codex", "1X"}, {"codex", "A B"},
	} {
		if err := checkEnvKey(tc.base, tc.key); !errors.Is(err, ErrInvalid) {
			t.Errorf("checkEnvKey(%q, %q) = %v, want ErrInvalid", tc.base, tc.key, err)
		}
	}
	for _, tc := range []struct{ base, key string }{
		// The service key env of a base is free for the service.
		{"codex", "CODEX_SERVICE_KEY"}, {"opencode", "OPENCODE_SERVICE_KEY"},
		{"pi", "PI_SERVICE_KEY"}, {"omp", "OMP_SERVICE_KEY"},
		{"codex", "OPENAI_API_KEY"}, {"claude", "CLAUDE_CODE_OAUTH_TOKEN"}, {"", "MY_KEY"}, {"pi", "lower_case"},
	} {
		if err := checkEnvKey(tc.base, tc.key); err != nil {
			t.Errorf("checkEnvKey(%q, %q) = %v", tc.base, tc.key, err)
		}
	}
}

func TestServiceChangeJSON(t *testing.T) {
	t.Parallel()
	var p Patch
	if err := json.Unmarshal([]byte(`{"model":"m"}`), &p); err != nil || p.Service.changed() {
		t.Fatalf("an absent field: %v %v", p.Service, err)
	}
	if in, err := p.Service.input(); err != nil || in != nil {
		t.Fatalf("the input of an absent field: %+v %v", in, err)
	}
	for _, bad := range []string{`{"service":"x"}`, `{"service":[1]}`, `{"service":{"model":5}}`, `{"service":nul}`} {
		if err := json.Unmarshal([]byte(bad), &p); err == nil {
			t.Errorf("%s: want an error", bad)
		}
	}
	if err := json.Unmarshal([]byte(`{"service":null}`), &p); err != nil || !p.Service.changed() || !p.Service.removes() {
		t.Fatalf("null: %v %v", p.Service, err)
	}
	if in, err := p.Service.input(); err != nil || in != nil {
		t.Fatalf("the input of null: %+v %v", in, err)
	}
	body := `{"service":{"label":"Z.ai","address":"https://api.z.ai/api/v1","model":"glm-5.4","key":"a-key"}}`
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	in, err := p.Service.input()
	if err != nil || p.Service.removes() || in == nil || in.Label != "Z.ai" || in.Model != "glm-5.4" || in.Key == nil || *in.Key != "a-key" {
		t.Fatalf("object: %+v %v", in, err)
	}
	// The field goes back as it came, and an absent field stays out.
	var back Patch
	if err := json.Unmarshal([]byte(body), &back); err != nil {
		t.Fatal(err)
	}
	if b, err := json.Marshal(back); err != nil || string(b) != body {
		t.Fatalf("marshal: %s %v", b, err)
	}
	if b, err := json.Marshal(Patch{}); err != nil || strings.Contains(string(b), "service") {
		t.Fatalf("marshal an absent field: %s %v", b, err)
	}
}

func TestCreateVariantFromMachine(t *testing.T) {
	r := newVariantRig(t)
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ZAI_API_KEY", "")
	write(t, filepath.Join(codexHome, "config.toml"), strings.ReplaceAll(zaiConfigTOML, "%s", codexHome))
	write(t, filepath.Join(codexHome, "auth.json"), `{"OPENAI_API_KEY":"zai-test-key"}`)
	write(t, filepath.Join(codexHome, "models.json"), zaiCatalog)
	ctx := t.Context()

	// No id and no key: the variant takes the id, the key, and the catalog
	// of the machine setup. A service on codex gives it a login of its own.
	r.remove(t, "zai")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "zai", Base: "codex", Label: "Z.ai", Service: &ServiceInput{
		Label: "Z.ai", Address: "https://api.z.ai/api/v1/", Model: "glm-5.4",
	}}); err != nil {
		t.Fatal(err)
	}
	cfg := loadConfig(t)
	want := &config.HarnessService{ID: "ZAI", Label: "Z.ai", Address: "https://api.z.ai/api/v1/", Model: "glm-5.4", Speaks: "responses"}
	if pin := pinOf(t, "zai"); !reflect.DeepEqual(pin.Service, want) || pin.Label != "Z.ai" || pin.Auth != AuthModeSeparate ||
		pin.Env["CODEX_SERVICE_KEY"] != "secret:harness.zai.CODEX_SERVICE_KEY" {
		t.Fatalf("pin: %+v", pinOf(t, "zai"))
	}
	if !cfg.HarnessEnabled("zai") || cfg.Tools.AuthMode("zai") != AuthModeSeparate || !Known("zai") ||
		!slices.Contains(AllNames(cfg), "zai") || countTopic(t, r.st, "harness.created") != 1 {
		t.Fatal("the variant is not on, not separate, not known, or not created")
	}
	// The key of the machine goes to the secret store only.
	if serviceSecret("zai") != "zai-test-key" || configHolds(t, "zai-test-key") || busHolds(t, r.st, "zai-test-key") {
		t.Fatal("the key must be in the secret store only")
	}
	if got := serviceCatalog("zai"); got != zaiCatalog {
		t.Fatalf("models.json is not the catalog of the machine: %s", got)
	}
	if got := ServiceOf(cfg, "zai"); !reflect.DeepEqual(got, &ServiceRow{
		ID: "ZAI", Label: "Z.ai", Address: "https://api.z.ai/api/v1/", Model: "glm-5.4", Speaks: "responses", Key: true,
	}) {
		t.Fatalf("row: %+v", got)
	}
	if SignIn(cfg, "zai") != SignInService || !envAccount(cfg, "zai") {
		t.Fatalf("sign-in: %q", SignIn(cfg, "zai"))
	}
	if got := Env(cfg, "zai"); !reflect.DeepEqual(got, []EnvValue{{Key: "CODEX_SERVICE_KEY", Secret: true, Set: true}}) {
		t.Fatalf("env: %+v", got)
	}

	// A key in the change wins over the key of the machine, and its id
	// over the id of the machine.
	r.remove(t, "zai-own")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "zai-own", Base: "codex", Service: &ServiceInput{
		ID: "my-zai", Label: "My Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "chat", Key: ptr("own-key"),
	}}); err != nil {
		t.Fatal(err)
	}
	if pin := pinOf(t, "zai-own"); !reflect.DeepEqual(pin.Service, &config.HarnessService{
		ID: "my-zai", Label: "My Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "chat",
	}) || serviceSecret("zai-own") != "own-key" {
		t.Fatalf("own pin: %+v", pinOf(t, "zai-own").Service)
	}

	// With no key on the machine, the variant waits for its key.
	if err := os.Remove(filepath.Join(codexHome, "auth.json")); err != nil {
		t.Fatal(err)
	}
	r.remove(t, "zai-open")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "zai-open", Base: "codex", Service: &ServiceInput{Address: "https://api.z.ai/api/v1", Model: "glm-5.4"}}); err != nil {
		t.Fatal(err)
	}
	if pin := pinOf(t, "zai-open"); !reflect.DeepEqual(pin.Service, &config.HarnessService{
		ID: "ZAI", Label: "ZAI", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "responses",
	}) || pin.Env["CODEX_SERVICE_KEY"] != "secret:harness.zai-open.CODEX_SERVICE_KEY" {
		t.Fatalf("open pin: %+v", pinOf(t, "zai-open"))
	}
	cfg = loadConfig(t)
	if serviceSecret("zai-open") != "" || ServiceOf(cfg, "zai-open").Key || SignIn(cfg, "zai-open") != SignInService {
		t.Fatal("the variant must wait for its key")
	}
	if got := Env(cfg, "zai-open"); !reflect.DeepEqual(got, []EnvValue{{Key: "CODEX_SERVICE_KEY", Secret: true}}) {
		t.Fatalf("open env: %+v", got)
	}
	// The machine gets a key later: the same service again takes it.
	write(t, filepath.Join(codexHome, "auth.json"), `{"OPENAI_API_KEY":"zai-test-key"}`)
	if err := r.svc.Apply(ctx, "zai-open", patchOf(t, `{"service":{"address":"https://api.z.ai/api/v1","model":"glm-5.4"}}`)); err != nil {
		t.Fatal(err)
	}
	if serviceSecret("zai-open") != "zai-test-key" || !ServiceOf(loadConfig(t), "zai-open").Key {
		t.Fatal("the variant did not take the key that the machine got")
	}

	// A variant of another service has its own id and one model.
	r.remove(t, "other")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "other", Base: "codex", Service: &ServiceInput{Address: "https://other.example/v1", Model: "m-1"}}); err != nil {
		t.Fatal(err)
	}
	var cat struct {
		Models []struct {
			Slug string `json:"slug"`
		} `json:"models"`
	}
	if pin := pinOf(t, "other"); pin.Service.ID != "other" || pin.Service.Label != "other" ||
		json.Unmarshal([]byte(serviceCatalog("other")), &cat) != nil || len(cat.Models) != 1 || cat.Models[0].Slug != "m-1" {
		t.Fatalf("other: %+v", pinOf(t, "other").Service)
	}

	// A service on codex or omp gives the variant a login of its own, even
	// when the change asks for a shared one. Pi and opencode keep the mode
	// of the change.
	r.remove(t, "zai-shared")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "zai-shared", Base: "codex", AuthMode: AuthModeShared, Service: &ServiceInput{
		Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
	}}); err != nil {
		t.Fatal(err)
	}
	r.remove(t, "omp-zai")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "omp-zai", Base: "omp", Service: &ServiceInput{
		Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
	}}); err != nil {
		t.Fatal(err)
	}
	// A variant of pi gets its models.json and its key env at creation, and
	// keeps the shared login.
	r.remove(t, "pi-zai")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "pi-zai", Base: "pi", Service: &ServiceInput{
		ID: "zai", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
	}}); err != nil {
		t.Fatal(err)
	}
	r.remove(t, "pi-own")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "pi-own", Base: "pi", AuthMode: AuthModeSeparate, Service: &ServiceInput{
		Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
	}}); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"zai-shared": AuthModeSeparate, "omp-zai": AuthModeSeparate, "pi-zai": AuthModeShared, "pi-own": AuthModeSeparate,
	} {
		if got := loadConfig(t).Tools.AuthMode(name); got != want {
			t.Errorf("auth mode of %s = %q, want %q", name, got, want)
		}
	}
	if pin := pinOf(t, "pi-zai"); pin.Env["PI_SERVICE_KEY"] != "secret:harness.pi-zai.PI_SERVICE_KEY" ||
		!strings.Contains(serviceCatalog("pi-zai"), `"apiKey":"${PI_SERVICE_KEY}"`) {
		t.Fatalf("pi pin: %+v", pinOf(t, "pi-zai"))
	}

	// A base that takes no service, a bad service, and an empty key give an
	// error and leave nothing behind.
	secretEnv := map[string]*EnvChange{"A": {Value: ptr("v"), Secret: ptr(true)}}
	for _, tc := range []struct {
		name string
		v    Variant
		want error
	}{
		{"no-svc", Variant{Name: "no-svc", Base: "claude", Env: secretEnv, Service: &ServiceInput{Address: "https://api.z.ai/api/anthropic", Model: "glm-5.4"}}, ErrUnsupported},
		{"bad-url", Variant{Name: "bad-url", Base: "codex", Env: secretEnv, Service: &ServiceInput{Address: "api.z.ai/v1", Model: "glm-5.4"}}, ErrInvalid},
		{"no-model", Variant{Name: "no-model", Base: "codex", Env: secretEnv, Service: &ServiceInput{Address: "https://api.z.ai/v1", Model: " "}}, ErrInvalid},
		{"bad-api", Variant{Name: "bad-api", Base: "pi", Env: secretEnv, Service: &ServiceInput{Address: "https://api.z.ai/v1", Model: "glm-5.4", Speaks: "responses"}}, ErrInvalid},
		{"bad-id", Variant{Name: "bad-id", Base: "codex", Env: secretEnv, Service: &ServiceInput{ID: "-zai", Address: "https://api.z.ai/v1", Model: "glm-5.4"}}, ErrInvalid},
		{"no-key", Variant{Name: "no-key", Base: "omp", Env: secretEnv, Service: &ServiceInput{Address: "https://api.z.ai/v1", Model: "glm-5.4", Key: ptr("")}}, ErrInvalid},
	} {
		if err := r.svc.CreateVariant(ctx, tc.v); !errors.Is(err, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, err, tc.want)
		}
		if cfg := loadConfig(t); cfg.Tools.Pin(tc.name) != nil || Known(tc.name) || secrets.HomeDir().Has("harness."+tc.name+".A") {
			t.Errorf("%s left a harness or a secret behind", tc.name)
		}
	}
	if n := countTopic(t, r.st, "harness.created"); n != 8 {
		t.Fatalf("harness.created: %d, want 8", n)
	}
}

func TestApplyServicePatch(t *testing.T) {
	r := newVariantRig(t)
	t.Setenv("CODEX_HOME", t.TempDir()) // no machine setup of codex
	t.Setenv("OPENAI_API_KEY", "")
	ctx := t.Context()
	r.remove(t, "cz")
	r.remove(t, "zai")
	if err := r.svc.CreateVariant(ctx, Variant{Name: "cz", Base: "claude"}); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.CreateVariant(ctx, Variant{Name: "zai", Base: "codex"}); err != nil {
		t.Fatal(err)
	}

	// Only a variant of a base that takes a service has one.
	for _, tc := range []struct{ name, body string }{
		{"codex", `{"service":` + zaiServiceJSON + `}`},
		{"codex", `{"service":null}`},
		{"cz", `{"service":` + zaiServiceJSON + `}`},
	} {
		if err := r.svc.Apply(ctx, tc.name, patchOf(t, tc.body)); !errors.Is(err, ErrUnsupported) {
			t.Errorf("%s %s: %v, want ErrUnsupported", tc.name, tc.body, err)
		}
	}
	// Nothing to remove on another base is no change.
	if err := r.svc.Apply(ctx, "cz", patchOf(t, `{"service":null}`)); err != nil || pinOf(t, "cz").Service != nil {
		t.Fatalf("a removal on a variant of claude: %v", err)
	}

	// A bad service changes nothing, also when it comes with another field.
	before := pinOf(t, "zai")
	for _, bad := range []string{
		`{"address":"api.z.ai/v1","model":"glm-5.4"}`,
		`{"address":"https://api.z.ai/api/v1","model":"glm-5.4","key":""}`,
		`{"address":"https://api.z.ai/api/v1","model":"glm-5.4","speaks":"responses-xl"}`,
	} {
		if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"label":"Changed","service":`+bad+`}`)); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v, want ErrInvalid", bad, err)
		}
	}
	if got := pinOf(t, "zai"); !reflect.DeepEqual(got, before) || serviceSecret("zai") != "" {
		t.Fatalf("a bad service changed the variant: %+v", got)
	}

	// Set. The key of the service goes to the secret store only. The service
	// gives a variant of codex a login of its own, and wins over a shared
	// mode in the same patch.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"label":"Z.AI","auth_mode":"shared","service":{"label":"Z.ai","address":"https://api.z.ai/api/v1","model":"glm-5.4","key":"service-key-1"}}`)); err != nil {
		t.Fatal(err)
	}
	want := &config.HarnessService{ID: "zai", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "responses"}
	if got := pinOf(t, "zai"); !reflect.DeepEqual(got.Service, want) || got.Label != "Z.AI" || got.Auth != AuthModeSeparate ||
		got.Env["CODEX_SERVICE_KEY"] != "secret:harness.zai.CODEX_SERVICE_KEY" {
		t.Fatalf("set: %+v", got)
	}
	if serviceSecret("zai") != "service-key-1" || configHolds(t, "service-key-1") || busHolds(t, r.st, "service-key-1") {
		t.Fatal("the key must be in the secret store only")
	}
	if got := serviceCatalog("zai"); !strings.Contains(got, `"slug":"glm-5.4"`) {
		t.Fatalf("models.json: %s", got)
	}
	cfg := loadConfig(t)
	if got := ServiceOf(cfg, "zai"); !reflect.DeepEqual(got, &ServiceRow{
		ID: "zai", Label: "Z.ai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4", Speaks: "responses", Key: true,
	}) {
		t.Fatalf("row: %+v", got)
	}
	if got := Env(cfg, "zai"); !reflect.DeepEqual(got, []EnvValue{{Key: "CODEX_SERVICE_KEY", Secret: true, Set: true}}) {
		t.Fatalf("env: %+v", got)
	}
	if SignIn(cfg, "zai") != SignInService || !envAccount(cfg, "zai") || lastAttr(t, r.st, "harness.updated", "service") != "zai" {
		t.Fatal("sign-in or bus after the set")
	}

	// Change with no key: the saved key stays.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"service":{"label":"Z.ai","address":"https://api.z.ai/api/v1","model":"glm-5.4-air"}}`)); err != nil {
		t.Fatal(err)
	}
	if got := pinOf(t, "zai"); got.Service.Model != "glm-5.4-air" || serviceSecret("zai") != "service-key-1" ||
		!strings.Contains(serviceCatalog("zai"), `"slug":"glm-5.4-air"`) {
		t.Fatalf("change: %+v", got.Service)
	}
	// Change with a key: the new key replaces the old one.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"service":{"label":"Z.ai","address":"https://api.z.ai/api/v1","model":"glm-5.4","key":"service-key-2"}}`)); err != nil {
		t.Fatal(err)
	}
	if serviceSecret("zai") != "service-key-2" {
		t.Fatal("the new key did not replace the old one")
	}
	// An absent field changes nothing.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"label":"Z.AI 2"}`)); err != nil {
		t.Fatal(err)
	}
	if got := pinOf(t, "zai"); got.Label != "Z.AI 2" || !reflect.DeepEqual(got.Service, want) || serviceSecret("zai") != "service-key-2" {
		t.Fatalf("an absent service field changed the service: %+v", got)
	}

	// The key also goes through the env of the variant, which is the route
	// of the CLI.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"env":{"CODEX_SERVICE_KEY":{"value":"service-key-3","secret":true}}}`)); err != nil {
		t.Fatal(err)
	}
	if serviceSecret("zai") != "service-key-3" || !ServiceOf(loadConfig(t), "zai").Key {
		t.Fatal("the key of the env")
	}
	// The env of a variant of codex refuses the keys that Trebi sets.
	if err := r.svc.SetEnv(ctx, "zai", map[string]*EnvChange{"CODEX_HOME": {}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("CODEX_HOME on a codex variant: %v", err)
	}

	// Removal: the service, the key secret, the env reference, and the file go.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"service":null}`)); err != nil {
		t.Fatal(err)
	}
	got := pinOf(t, "zai")
	if got.Service != nil || len(got.Env) != 0 || secrets.HomeDir().Has("harness.zai.CODEX_SERVICE_KEY") ||
		fileExists(filepath.Join(config.HarnessDir("zai"), "models.json")) {
		t.Fatalf("after the removal: %+v", got)
	}
	cfg = loadConfig(t)
	// The removal keeps the login of its own that the service gave.
	if ServiceOf(cfg, "zai") != nil || len(Env(cfg, "zai")) != 0 || cfg.Tools.AuthMode("zai") != AuthModeSeparate ||
		SignIn(cfg, "zai") != SignInOwn || lastAttr(t, r.st, "harness.updated", "service") != "" {
		t.Fatal("the row after the removal")
	}

	// The variant goes with the secret of its key.
	if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"service":{"address":"https://api.z.ai/api/v1","model":"glm-5.4","key":"last-key"}}`)); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.DeleteVariant(ctx, "zai"); err != nil {
		t.Fatal(err)
	}
	if secrets.HomeDir().Has("harness.zai.CODEX_SERVICE_KEY") || Known("zai") || fileExists(config.HarnessDir("zai")) {
		t.Fatal("the variant left a secret or a folder")
	}
	if busHolds(t, r.st, "service-key-") || busHolds(t, r.st, "last-key") {
		t.Fatal("the bus holds a key")
	}
}

// variantRig is a harness service with no driver on a config that turns
// codex and claude on.
type variantRig struct {
	svc *Service
	st  *store.Store
}

// A service that goes away leaves the config.toml in the home of a codex
// variant. The model keys go back to the machine model when the machine
// setup asks OpenAI, and go when it names another service or no model.
func TestServiceRemovalCleansCodexHome(t *testing.T) {
	r := newVariantRig(t)
	ctx := t.Context()
	codexHome := t.TempDir()
	t.Setenv("CODEX_HOME", codexHome)
	t.Setenv("OPENAI_API_KEY", "")
	t.Setenv("ZAI_API_KEY", "")
	for _, tc := range []struct {
		name, id, table, user, want string
	}{
		{name: "plain", id: "zai", table: "zai", want: ""},
		{name: "dotted", id: "z.ai", table: `"z.ai"`, want: ""},
		{name: "openai", id: "zai", table: "zai", user: "model_provider = \"openai\"\nmodel = \"gpt-5.5\"\n", want: "model = \"gpt-5.5\"\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.user != "" {
				write(t, filepath.Join(codexHome, "config.toml"), tc.user)
			} else if err := os.Remove(filepath.Join(codexHome, "config.toml")); err != nil && !errors.Is(err, os.ErrNotExist) {
				t.Fatal(err)
			}
			r.remove(t, "zai")
			if err := r.svc.CreateVariant(ctx, Variant{Name: "zai", Base: "codex", Service: &ServiceInput{
				ID: tc.id, Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
			}}); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(config.HarnessDir("zai"), "config.toml")
			home := "model_provider = \"" + tc.id + "\"\nmodel = \"glm-5.4\"\nmodel_catalog_json = \"/h/models.json\"\n\n[model_providers." + tc.table + "]\n" +
				"name = \"zai\"\nbase_url = \"https://api.z.ai/api/v1\"\nwire_api = \"responses\"\nenv_key = \"CODEX_SERVICE_KEY\"\n\n[models]\ndefault = \"glm-5.4\"\n"
			write(t, path, home)
			if err := r.svc.Apply(ctx, "zai", patchOf(t, `{"service":null}`)); err != nil {
				t.Fatal(err)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			got := string(data)
			// The empty table header of the provider stays: it is valid TOML,
			// and nothing names it.
			for _, stale := range []string{"model_provider =", "model_catalog_json =", "base_url", "CODEX_SERVICE_KEY", "glm-5.4", `default = `} {
				if strings.Contains(got, stale) {
					t.Errorf("the home keeps %q:\n%s", stale, got)
				}
			}
			// keyLines leaves out the blank lines and the empty table headers.
			keyLines := func(s string) string {
				var out []string
				for line := range strings.SplitSeq(s, "\n") {
					if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "[") {
						out = append(out, line)
					}
				}
				return strings.Join(out, "\n")
			}
			if keyLines(got) != strings.TrimSpace(tc.want) {
				t.Errorf("home:\n%s\nwant:\n%s", got, tc.want)
			}
		})
	}
}

// A service that goes away takes its model default out of the settings of a
// pi or omp variant. The other settings stay.
func TestServiceRemovalCleansPiSettings(t *testing.T) {
	r := newVariantRig(t)
	ctx := t.Context()
	for _, tc := range []struct{ name, base string }{{"pi-zai", "pi"}, {"omp-zai", "omp"}} {
		r.remove(t, tc.name)
		if err := r.svc.CreateVariant(ctx, Variant{Name: tc.name, Base: tc.base, Service: &ServiceInput{
			ID: "zai", Address: "https://api.z.ai/api/v1", Model: "glm-5.4",
		}}); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(config.HarnessDir(tc.name), "settings.json")
		write(t, path, "{\n  \"quietStartup\": true,\n  \"defaultProvider\": \"zai\",\n  \"defaultModel\": \"glm-5.4\"\n}\n")
		if err := r.svc.Apply(ctx, tc.name, patchOf(t, `{"service":null}`)); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if got := string(data); strings.Contains(got, "default") || !strings.Contains(got, "quietStartup") {
			t.Errorf("%s: settings:\n%s", tc.name, got)
		}
	}
}

func newVariantRig(t *testing.T) *variantRig {
	t.Helper()
	withConfig(t, "tools:\n  codex:\n    enabled: true\n  claude:\n    enabled: true\n")
	st := openStore(t)
	return &variantRig{svc: New(st, nil, Options{}), st: st}
}

// remove drops the variant name at the end of the test.
func (r *variantRig) remove(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		if err := r.svc.DeleteVariant(context.Background(), name); err != nil && !errors.Is(err, ErrNotVariant) {
			t.Error(err)
		}
	})
}

// isolated skips the test when the run does not use a temporary home.
func isolated(t *testing.T) {
	t.Helper()
	if hometest.Dir() == "" {
		t.Skip("the run is not isolated, and the home is the real one")
	}
}

// withConfig writes body to the config.yaml of the test home. The old
// content comes back at the end of the test.
func withConfig(t *testing.T, body string) {
	t.Helper()
	isolated(t)
	path := home.ConfigPath()
	old, err := os.ReadFile(path)
	t.Cleanup(func() {
		if err != nil {
			_ = os.Remove(path) // the file was not there before
			return
		}
		write(t, path, string(old))
	})
	write(t, path, body)
}

func loadConfig(t *testing.T) *config.Config {
	t.Helper()
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// pinOf gives the pin of the variant name in config.yaml.
func pinOf(t *testing.T, name string) *config.ToolPin {
	t.Helper()
	pin := loadConfig(t).Tools.Pin(name)
	if pin == nil {
		t.Fatalf("%s has no pin", name)
	}
	return pin
}

// serviceSecret gives the saved key of the service of name, or "".
func serviceSecret(name string) string {
	v, err := secrets.Get("harness." + name + "." + ServiceKeyEnv("codex"))
	if err != nil {
		return ""
	}
	return string(v)
}

// serviceCatalog gives models.json in the home of name, or "".
func serviceCatalog(name string) string {
	b, err := os.ReadFile(filepath.Join(config.HarnessDir(name), modelsFile))
	if err != nil {
		return ""
	}
	return string(b)
}

// configHolds reports whether the config.yaml of the test home holds text.
func configHolds(t *testing.T, text string) bool {
	t.Helper()
	data, err := os.ReadFile(home.ConfigPath())
	if err != nil {
		t.Fatal(err)
	}
	return strings.Contains(string(data), text)
}

func patchOf(t *testing.T, body string) Patch {
	t.Helper()
	var p Patch
	if err := json.Unmarshal([]byte(body), &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func ptr[T any](v T) *T { return &v }

// busHolds reports whether an event of the bus holds text in its attrs.
func busHolds(t *testing.T, st *store.Store, text string) bool {
	t.Helper()
	rows, err := st.DB().Query(`SELECT COALESCE(attrs_json, '') FROM event_log`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var attrs string
		if err := rows.Scan(&attrs); err != nil {
			t.Fatal(err)
		}
		if strings.Contains(attrs, text) {
			return true
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return false
}

// lastAttr gives an attr of the last event of a topic.
func lastAttr(t *testing.T, st *store.Store, topic, attr string) string {
	t.Helper()
	var got string
	err := st.DB().QueryRow(`SELECT COALESCE(json_extract(attrs_json, '$.`+attr+`'), '') FROM event_log WHERE topic=? ORDER BY seq DESC LIMIT 1`, topic).Scan(&got)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
