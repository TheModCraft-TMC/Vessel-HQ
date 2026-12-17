package composepolicy

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// A rendered release with a database preset, digest-pinned web image, managed
// volume and namespaced labels.
const release = `services:
  db:
    image: postgres:18-alpine
    expose:
      - '5432'
    environment:
      POSTGRES_DB: '${POSTGRES_DB:-app}'
      POSTGRES_PASSWORD: '${POSTGRES_PASSWORD:?required}'
    volumes:
      - db-data:/var/lib/postgresql
    healthcheck:
      test:
        - CMD-SHELL
        - "sh -c 'PGPASSWORD=\"$$POSTGRES_PASSWORD\" psql -qtAc \"select 1\"'"
      interval: '5s'
      retries: 24
  web:
    image: ghcr.io/example/shop-web@sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
    expose:
      - '3000'
    environment:
      DATABASE_URL: 'postgres://app:${POSTGRES_PASSWORD:?required}@db:5432/${POSTGRES_DB:-app}'
      PORT: '3000'
    depends_on:
      db:
        condition: service_healthy
    labels:
      example.proxy.routes: "[\"/\"]"
      example.release.version: '1.2.0'
volumes:
  db-data:
    name: example-shop--db-data
    labels:
      example.project: shop
`

var env = map[string]string{"POSTGRES_DB": "app", "POSTGRES_PASSWORD": "secret"}

func opts() Options {
	return Options{ProjectName: "shop", LabelPrefixes: []string{"example."}}
}

func TestReleaseIsAccepted(t *testing.T) {
	summary, err := Check(context.Background(), []byte(release), env, opts())
	if err != nil {
		t.Fatalf("expected release to pass: %v", err)
	}
	if len(summary.Services) != 2 || summary.Services[1].Image == "" {
		t.Fatalf("unexpected summary: %+v", summary)
	}
	if strings.Join(summary.Volumes, ",") != "example-shop--db-data" {
		t.Fatalf("unexpected volumes: %v", summary.Volumes)
	}
	if strings.Join(summary.Variables, ",") != "POSTGRES_DB,POSTGRES_PASSWORD" {
		t.Fatalf("unexpected variables: %v", summary.Variables)
	}
}

func TestMissingVariableIsRefused(t *testing.T) {
	_, err := Check(context.Background(), []byte(release), map[string]string{"POSTGRES_DB": "app"}, opts())
	if !errors.Is(err, ErrPolicy) {
		t.Fatalf("expected a policy refusal, got %v", err)
	}
}

func TestEscapes(t *testing.T) {
	base := "services:\n  app:\n    image: alpine:3\n"
	cases := map[string]string{
		"bind mount short":       base + "    volumes:\n      - /:/host\n",
		"bind mount long":        base + "    volumes:\n      - type: bind\n        source: /\n        target: /host\n",
		"undeclared volume":      base + "    volumes:\n      - other:/data\n",
		"external volume":        base + "    volumes:\n      - data:/data\nvolumes:\n  data:\n    external: true\n",
		"volume driver opts":     base + "    volumes:\n      - data:/data\nvolumes:\n  data:\n    driver_opts:\n      type: none\n      o: bind\n      device: /\n",
		"privileged":             base + "    privileged: true\n",
		"host network":           base + "    network_mode: host\n",
		"join container":         base + "    network_mode: container:vessel\n",
		"pid container":          base + "    pid: container:vessel\n",
		"ipc host":               base + "    ipc: host\n",
		"userns":                 base + "    userns_mode: host\n",
		"cgroup rules":           base + "    device_cgroup_rules:\n      - 'b *:* rwm'\n",
		"devices":                base + "    devices:\n      - /dev/sda:/dev/sda\n",
		"cap add":                base + "    cap_add:\n      - SYS_ADMIN\n",
		"security opt":           base + "    security_opt:\n      - apparmor:unconfined\n",
		"runtime":                base + "    runtime: runc\n",
		"build":                  "services:\n  app:\n    image: x\n    build: .\n",
		"hook":                   base + "    post_start:\n      - command: id\n        privileged: true\n",
		"env file":               base + "    env_file: /etc/passwd\n",
		"include":                "include:\n  - other.yaml\n" + base,
		"configs":                base + "configs:\n  c:\n    file: /etc/shadow\n",
		"project name":           "name: other\n" + base,
		"ports not approved":     base + "    ports:\n      - '80:80'\n",
		"reserved label":         base + "    labels:\n      traefik.http.routers.x.rule: Host(`console`)\n",
		"access control label":   base + "    labels:\n      io.portainer.accesscontrol.public: 'true'\n",
		"unapproved label":       base + "    labels:\n      other.key: x\n",
		"variable in label":      base + "    labels:\n      example.leak: ${POSTGRES_PASSWORD}\n",
		"variable in image":      "services:\n  app:\n    image: evil.example/${POSTGRES_PASSWORD}\n",
		"variable in command":    base + "    command: echo ${POSTGRES_PASSWORD}\n",
		"variable in volume":     base + "    volumes:\n      - ${SRC}:/data\n",
		"host variable":          base + "    environment:\n      X: ${PORTAINER_SECRET}\n",
		"anchor":                 "x: &a\n  image: alpine\nservices:\n  app: *a\n",
		"merge key":              base + "    <<: {}\n",
		"unknown future key":     base + "    models:\n      - m\n",
		"logging driver":         base + "    logging:\n      driver: syslog\n",
		"external network":       base + "    networks:\n      - edge\nnetworks:\n  edge:\n    external: true\n",
		"network name":           base + "networks:\n  edge:\n    name: bridge\n",
		"two documents":          base + "---\n" + base,
		"deploy replicas":        base + "    deploy:\n      replicas: 1000\n",
		"provider":               "services:\n  app:\n    provider:\n      type: model\n",
		"swarm extends":          base + "    extends:\n      file: /etc/x.yaml\n      service: y\n",
		"no image":               "services:\n  app:\n    command: id\n",
		"escaped container name": base + "    container_name: vessel\n",
		"bare env list entry":    base + "    environment:\n      - PATH\n",
		"null env value":         base + "    environment:\n      HOME:\n",
		"tilde env value":        base + "    environment:\n      HOME: ~\n",
		"nested default":         base + "    environment:\n      A: ${POSTGRES_DB:-${HOSTNAME}}\n",
		"volume label variable":  base + "    volumes:\n      - data:/data\nvolumes:\n  data:\n    labels:\n      example.a: ${POSTGRES_DB}\n",
		"network label variable": base + "networks:\n  web:\n    labels:\n      example.a: ${POSTGRES_DB}\n",
		"binary tag":             base + "    labels:\n      example.a: !!binary JHtQT1NUR1JFU19EQn0=\n",
		"custom tag":             base + "    command: !custom id\n",
		"nested host variable":   base + "    environment:\n      A: ${POSTGRES_DB:+${PORTAINER_X}}\n",
		"nested plain host name": base + "    environment:\n      A: ${POSTGRES_DB:+$COMPOSE_FILE}\n",
		"bad expression":         base + "    environment:\n      A: ${POSTGRES_DB:x}\n",
		"volume subpath":         base + "    volumes:\n      - type: volume\n        source: data\n        target: /data\n        volume:\n          subpath: x\nvolumes:\n  data: {}\n",
		"int tag on string":      base + "    environment:\n      A: !!int \"5\"\n",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := Check(context.Background(), []byte(content), env, opts())
			if !errors.Is(err, ErrPolicy) {
				t.Fatalf("expected a policy refusal, got %v", err)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("refusal leaks a value: %v", err)
			}
		})
	}
}

func TestNestedDefaultsAndOptionalVariables(t *testing.T) {
	// The shape Portler renders when one default reads another service's value.
	content := "services:\n  app:\n    image: alpine:3\n    environment:\n      URL: '${URL:-postgres://app:${PASSWORD:?required}@db/${DB:-app}}'\n      FLAG: ${FLAG:-on}\n      PLAIN: $PLAIN\n"
	values := map[string]string{"PASSWORD": "secret"}
	o := opts()
	o.Unset = []string{"URL", "DB", "FLAG", "PLAIN"}
	summary, err := Check(context.Background(), []byte(content), values, o)
	if err != nil {
		t.Fatalf("expected optional variables to stay unset: %v", err)
	}
	if strings.Join(summary.Variables, ",") != "DB,FLAG,PASSWORD,PLAIN,URL" || strings.Join(summary.Required, ",") != "PASSWORD" {
		t.Fatalf("unexpected variables: %+v %+v", summary.Variables, summary.Required)
	}

	o.Unset = append(o.Unset, "PASSWORD")
	_, err = Check(context.Background(), []byte(content), map[string]string{}, o)
	if err == nil || !strings.Contains(err.Error(), "values are required for: PASSWORD") {
		t.Fatalf("expected the required variable to be named, got %v", err)
	}
}

func TestVariableRefs(t *testing.T) {
	refs, err := variableRefs("$$A $B ${C} ${D:-${E?x}$F} $${G} ${H:+x} $")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]bool{"B": false, "C": false, "D": false, "E": true, "F": false, "H": false}
	if len(refs) != len(want) {
		t.Fatalf("got %v", refs)
	}
	for name, required := range want {
		if got, ok := refs[name]; !ok || got != required {
			t.Fatalf("got %v", refs)
		}
	}
	for _, bad := range []string{"${}", "${1A}", "${A", "${A:x}", "${A!}", "$KEY", "$Aſ", "${ſAMPLE}", "${AK}"} {
		if _, err := variableRefs(bad); err == nil {
			t.Errorf("expected %q to be refused", bad)
		}
	}
}

func TestLongVolumeWithNocopy(t *testing.T) {
	content := "services:\n  app:\n    image: alpine:3\n    volumes:\n      - type: volume\n        source: data\n        target: /data\n        volume:\n          nocopy: true\nvolumes:\n  data: {}\n"
	if _, err := Check(context.Background(), []byte(content), env, opts()); err != nil {
		t.Fatalf("expected nocopy to pass: %v", err)
	}
}

func TestSummaryListsAreNeverNull(t *testing.T) {
	summary, err := Check(context.Background(), []byte("services:\n  app:\n    image: alpine:3\n    environment:\n      WHEN: 2026-12-17\n"), env, opts())
	if err != nil {
		t.Fatal(err)
	}
	if summary.Volumes == nil || summary.Networks == nil || summary.Variables == nil || summary.Services[0].Ports == nil {
		t.Fatalf("expected empty lists, got %+v", summary)
	}
}

func TestPortsWhenApproved(t *testing.T) {
	content := "services:\n  app:\n    image: alpine:3\n    ports:\n      - '127.0.0.1:8080:80'\n"
	o := opts()
	o.PublishPorts = true
	summary, err := Check(context.Background(), []byte(content), env, o)
	if err != nil || len(summary.Services[0].Ports) != 1 {
		t.Fatalf("expected ports to pass when approved: %v %+v", err, summary)
	}
}

func TestEnvNamesAndValues(t *testing.T) {
	for _, name := range []string{"COMPOSE_PROFILES", "compose_file", "DOCKER_HOST", "PORTAINER_X", "1BAD", "A-B"} {
		if ValidateEnvName(name) == nil {
			t.Errorf("expected %s to be refused", name)
		}
	}
	// The answer must not depend on the server's own environment.
	for _, name := range []string{"SESSION_SECRET", "PATH", "HOME"} {
		if err := ValidateEnvName(name); err != nil {
			t.Errorf("expected %s to pass: %v", name, err)
		}
	}
	for _, value := range []string{"a\nB=1", "a\r", "${HOME}", "a'b", "a\"b", "a\\b", "a #c", " lead", "x\x00"} {
		if ValidateEnvValue(value) == nil {
			t.Errorf("expected %q to be refused", value)
		}
	}
	if err := ValidateEnvValue("Zq9-long_secret.value+/="); err != nil {
		t.Errorf("expected plain secret to pass: %v", err)
	}
}

func TestLabelPrefixes(t *testing.T) {
	for _, prefix := range []string{"com.", "io.", "traefik.", "com.docker.", "io.portainer.", "a.", "Example.", "example", ".", "com.docker.compose."} {
		if ValidateLabelPrefix(prefix) == nil {
			t.Errorf("expected %q to be refused", prefix)
		}
	}
	for _, prefix := range []string{"example.", "dev.example.release."} {
		if err := ValidateLabelPrefix(prefix); err != nil {
			t.Errorf("expected %q to pass: %v", prefix, err)
		}
	}
	if LabelAllowed("example.", []string{"example."}) {
		t.Error("the bare prefix itself is not a label key")
	}
}

func TestRestartPolicies(t *testing.T) {
	for value, ok := range map[string]bool{"on-failure:3": true, "unless-stopped": true, "on-failure:x": false, "sometimes": false} {
		content := "services:\n  app:\n    image: alpine:3\n    restart: " + value + "\n"
		_, err := Check(context.Background(), []byte(content), env, opts())
		if (err == nil) != ok {
			t.Errorf("restart %s: got %v", value, err)
		}
	}
}

func TestPortTextMatchesDocker(t *testing.T) {
	o := opts()
	o.PublishPorts = true
	content := "services:\n  app:\n    image: alpine:3\n    ports:\n      - '127.0.0.1:8080:80'\n    expose:\n      - '3000'\n"
	summary, err := Check(context.Background(), []byte(content), env, o)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(summary.Services[0].Ports, ",") != "127.0.0.1:8080->80/tcp" {
		t.Fatalf("got %v", summary.Services[0].Ports)
	}
}

func TestSummaryListsTheDefaultNetwork(t *testing.T) {
	content := "services:\n  app:\n    image: alpine:3\n  other:\n    image: alpine:3\n    networks:\n      - web\nnetworks:\n  web: {}\n"
	summary, err := Check(context.Background(), []byte(content), env, opts())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(summary.Networks, ",") != "shop_default,shop_web" {
		t.Fatalf("got %v", summary.Networks)
	}
}
