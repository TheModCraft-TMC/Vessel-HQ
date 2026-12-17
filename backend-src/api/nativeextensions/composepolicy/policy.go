// Package composepolicy is the deny-by-default Compose profile for stacks that a
// native extension creates or rewrites. It applies to administrators too: the
// normal stack handlers skip user validation for them, and an extension's
// Compose input is untrusted even when its package is approved.
//
// The profile is an allowlist. Anything it does not list is refused, including
// keys a future Compose version adds. It is not a container sandbox: images still
// run code of the extension's choosing on the environment.
package composepolicy

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"regexp"
	"slices"
	"sort"
	"strings"

	composeloader "github.com/compose-spec/compose-go/v2/loader"
	composetypes "github.com/compose-spec/compose-go/v2/types"
	"go.yaml.in/yaml/v3"
)

const (
	MaxFileBytes   = 96 * 1024
	MaxServices    = 32
	MaxVolumes     = 32
	MaxNetworks    = 8
	MaxEnv         = 100
	MaxValueBytes  = 16 * 1024
	MaxLabelValue  = 4096
	maxLabelsTotal = 256
)

// ErrPolicy marks a refusal by the profile. Its message is safe to return: it
// names keys and services, never values.
var ErrPolicy = errors.New("compose policy")

func refuse(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrPolicy, fmt.Sprintf(format, args...))
}

// Options are the approved scopes of one grant.
type Options struct {
	// ProjectName is the normalized stack name used as the Compose project.
	ProjectName string
	// LabelPrefixes are the approved label namespaces, for example "example.".
	LabelPrefixes []string
	// PublishPorts allows `ports:` on services.
	PublishPorts bool
	// Unset are declared variables that will have no value. They are allowed
	// unless the file requires them with a `?` form.
	Unset []string
}

// Service is the host-authored summary of one service.
type Service struct {
	Name    string   `json:"name"`
	Image   string   `json:"image"`
	Ports   []string `json:"ports"`
	Volumes []string `json:"volumes"`
	Labels  []string `json:"labels"`
}

// Summary is what the host shows in its confirmation dialog.
type Summary struct {
	Services []Service `json:"services"`
	// Volumes are the Docker volume names the stack will use.
	Volumes  []string `json:"volumes"`
	Networks []string `json:"networks"`
	// Variables are the variables the file references, sorted.
	Variables []string `json:"variables"`
	// Required are the variables a `${NAME?...}` or `${NAME:?...}` form
	// needs, sorted. The others may stay unset and use the file's default.
	Required []string `json:"required"`
}

var (
	envName       = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
	keyName       = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
	restartPolicy = regexp.MustCompile(`^(no|always|unless-stopped|on-failure(:[0-9]{1,3})?)$`)
	labelPrefix   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*(\.[a-z0-9][a-z0-9-]*)*\.$`)
)

// variableRefs lists every name a `$` in value can look up, at any depth:
// `$NAME`, `${NAME}` and `${NAME<op>...}`, including those inside defaults.
// `$$` is a literal dollar sign. A name is required when a `?` form uses it.
// This reads more names than Compose may use, never fewer.
func variableRefs(value string) (map[string]bool, error) {
	refs := map[string]bool{}
	add := func(name string, required bool) { refs[name] = refs[name] || required }
	isStart := func(c byte) bool { return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') }
	isPart := func(c byte) bool { return isStart(c) || (c >= '0' && c <= '9') }
	for i := 0; i < len(value); i++ {
		if value[i] != '$' || i+1 >= len(value) {
			continue
		}
		next := value[i+1]
		// Compose matches names without regard to case, which also lets some
		// non-ASCII letters start or continue a name. Refuse them.
		nonASCII := func(at int) bool { return at < len(value) && value[at] >= 0x80 }
		switch {
		case nonASCII(i + 1):
			return nil, ErrPolicy
		case next == '$':
			i++
		case isStart(next):
			j := i + 1
			for j < len(value) && isPart(value[j]) {
				j++
			}
			if nonASCII(j) {
				return nil, ErrPolicy
			}
			add(value[i+1:j], false)
			i = j - 1
		case next == '{':
			j := i + 2
			for j < len(value) && isPart(value[j]) {
				j++
			}
			name := value[i+2 : j]
			if !envName.MatchString(name) || j >= len(value) || nonASCII(j) {
				return nil, ErrPolicy
			}
			op := value[j:]
			switch {
			case op[0] == '}' || strings.HasPrefix(op, ":-") || strings.HasPrefix(op, ":+") || op[0] == '-' || op[0] == '+':
				add(name, false)
			case strings.HasPrefix(op, ":?") || op[0] == '?':
				add(name, true)
			default:
				return nil, ErrPolicy
			}
			// Keep scanning inside the default: it may hold more references.
			i = j - 1
		}
	}
	return refs, nil
}

var reservedEnvPrefixes = []string{"COMPOSE_", "DOCKER_", "BUILDKIT_", "PORTAINER_", "VESSEL_"}

// Label namespaces that Docker, Vessel, access control or proxies act on.
var deniedLabelPrefixes = []string{"com.docker.", "io.portainer.", "io.vesselhq.", "traefik.", "org.opencontainers.", "com.centurylinklabs.", "com.getarcaneapp."}

var bareSuffixes = []string{"com.", "org.", "io.", "net.", "dev.", "app."}

// ValidateLabelPrefix checks one approved label namespace.
func ValidateLabelPrefix(prefix string) error {
	if len(prefix) < 5 || len(prefix) > 64 || !labelPrefix.MatchString(prefix) || slices.Contains(bareSuffixes, prefix) {
		return errors.New("label prefixes need a namespace of at least four characters and a trailing dot, such as example.")
	}
	for _, denied := range deniedLabelPrefixes {
		if strings.HasPrefix(prefix, denied) || strings.HasPrefix(denied, prefix) {
			return fmt.Errorf("label prefix %q overlaps a reserved namespace", prefix)
		}
	}
	return nil
}

// ValidateLabelPrefixes checks a grant's prefix list.
func ValidateLabelPrefixes(prefixes []string) error {
	if len(prefixes) == 0 || len(prefixes) > 8 {
		return errors.New("between one and eight label prefixes required")
	}
	seen := map[string]bool{}
	for _, prefix := range prefixes {
		if seen[prefix] {
			return errors.New("duplicate label prefix")
		}
		seen[prefix] = true
		if err := ValidateLabelPrefix(prefix); err != nil {
			return err
		}
	}
	return nil
}

// LabelAllowed reports whether a label key is in an approved, non-reserved namespace.
func LabelAllowed(key string, prefixes []string) bool {
	for _, denied := range deniedLabelPrefixes {
		if strings.HasPrefix(key, denied) {
			return false
		}
	}
	for _, prefix := range prefixes {
		if strings.HasPrefix(key, prefix) && len(key) > len(prefix) {
			return true
		}
	}
	return false
}

// ValidateEnvName checks a stack variable name.
func ValidateEnvName(name string) error {
	if !envName.MatchString(name) {
		return refuse("variable names must match [A-Za-z_][A-Za-z0-9_]*")
	}
	upper := strings.ToUpper(name)
	for _, prefix := range reservedEnvPrefixes {
		if strings.HasPrefix(upper, prefix) {
			return refuse("variable %s uses a reserved prefix", name)
		}
	}
	// Compose only reads COMPOSE_ and PORTAINER_ names from the server's own
	// environment, and both prefixes are reserved above.
	return nil
}

// ValidateEnvValue checks a value for the unquoted dotenv file Vessel writes.
func ValidateEnvValue(value string) error {
	if len(value) > MaxValueBytes {
		return refuse("variable value too long")
	}
	if value != strings.TrimSpace(value) {
		return refuse("variable values cannot start or end with whitespace")
	}
	for _, r := range value {
		if r < 0x20 || r == 0x7f || strings.ContainsRune("$'\"\\`#", r) {
			return refuse("variable values cannot contain control characters or any of $ ' \" \\ ` #")
		}
	}
	return nil
}

var topLevelKeys = []string{"services", "volumes", "networks", "version"}

var serviceKeys = []string{
	"image", "command", "entrypoint", "environment", "labels", "expose", "healthcheck",
	"depends_on", "restart", "deploy", "volumes", "networks", "user", "working_dir",
	"stop_signal", "stop_grace_period", "init", "read_only", "tmpfs", "hostname",
	"cap_drop", "mem_limit", "mem_reservation", "cpus", "pids_limit", "ports",
}

// Check validates content against the profile. env holds the value of every
// variable the deployment will have; a dry run passes placeholders.
func Check(ctx context.Context, content []byte, env map[string]string, opts Options) (Summary, error) {
	var summary Summary
	if len(content) == 0 || len(content) > MaxFileBytes {
		return summary, refuse("the Compose file must be between 1 byte and %d KiB", MaxFileBytes/1024)
	}
	if opts.ProjectName == "" {
		return summary, refuse("project name required")
	}
	var doc yaml.Node
	decoder := yaml.NewDecoder(bytes.NewReader(content))
	if err := decoder.Decode(&doc); err != nil {
		return summary, refuse("the Compose file is not valid YAML")
	}
	var extra yaml.Node
	if decoder.Decode(&extra) == nil {
		return summary, refuse("the Compose file must contain one YAML document")
	}
	if err := rejectAliases(&doc); err != nil {
		return summary, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return summary, refuse("the Compose file must be a mapping")
	}
	root := doc.Content[0]
	top, err := mapping(root, "the file")
	if err != nil {
		return summary, err
	}
	for key := range top {
		if !slices.Contains(topLevelKeys, key) {
			return summary, refuse("top-level key %q is not allowed", key)
		}
	}

	volumes, err := checkTopVolumes(top["volumes"], opts)
	if err != nil {
		return summary, err
	}
	networks, err := checkTopNetworks(top["networks"], opts)
	if err != nil {
		return summary, err
	}
	services, err := mapping(top["services"], "services")
	if err != nil || len(services) == 0 {
		return summary, refuse("at least one service is required")
	}
	if len(services) > MaxServices {
		return summary, refuse("at most %d services are allowed", MaxServices)
	}

	references := map[string]bool{}
	labelCount := 0
	for _, name := range sortedKeys(services) {
		if !keyName.MatchString(name) {
			return summary, refuse("service name %q is not allowed", name)
		}
		count, err := checkService(name, services[name], volumes, networks, opts, references)
		if err != nil {
			return summary, err
		}
		labelCount += count
	}
	if labelCount > maxLabelsTotal {
		return summary, refuse("too many labels")
	}
	unset := map[string]bool{}
	for _, name := range opts.Unset {
		unset[name] = true
	}
	missing := []string{}
	for _, name := range sortedKeys(references) {
		if err := ValidateEnvName(name); err != nil {
			return summary, err
		}
		if _, ok := env[name]; !ok && !unset[name] {
			return summary, refuse("variable %s is referenced but not declared", name)
		}
		if unset[name] && references[name] {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return summary, refuse("values are required for: %s", strings.Join(missing, ", "))
	}
	return load(ctx, content, env, opts, volumes, references)
}

// checkService returns the number of labels it saw.
func checkService(name string, node *yaml.Node, volumes, networks map[string]bool, opts Options, references map[string]bool) (int, error) {
	fields, err := mapping(node, "service "+name)
	if err != nil {
		return 0, err
	}
	for key := range fields {
		if !slices.Contains(serviceKeys, key) {
			return 0, refuse("service %s: key %q is not allowed", name, key)
		}
	}
	image := fields["image"]
	if image == nil || image.Kind != yaml.ScalarNode || strings.TrimSpace(image.Value) == "" {
		return 0, refuse("service %s: a literal image is required", name)
	}
	for key, value := range fields {
		if key == "environment" {
			if err := checkEnvironment(name, value, references); err != nil {
				return 0, err
			}
			continue
		}
		// Interpolation is allowed only in environment values, so a kept value
		// cannot move into labels, image names, commands or mounts.
		if err := literalOnly(value); err != nil {
			return 0, refuse("service %s: %s: variables are only allowed in environment values", name, key)
		}
	}
	if ports := fields["ports"]; ports != nil && !opts.PublishPorts {
		return 0, refuse("service %s: publishing ports is not approved", name)
	}
	if err := checkServiceVolumes(name, fields["volumes"], volumes); err != nil {
		return 0, err
	}
	if err := checkServiceNetworks(name, fields["networks"], networks); err != nil {
		return 0, err
	}
	if deploy := fields["deploy"]; deploy != nil {
		keys, err := mapping(deploy, "deploy")
		if err != nil {
			return 0, refuse("service %s: deploy must be a mapping", name)
		}
		for key := range keys {
			if key != "resources" {
				return 0, refuse("service %s: deploy.%s is not allowed", name, key)
			}
		}
		if err := checkResources(name, keys["resources"]); err != nil {
			return 0, err
		}
	}
	if health := fields["healthcheck"]; health != nil {
		keys, err := mapping(health, "healthcheck")
		if err != nil {
			return 0, refuse("service %s: healthcheck must be a mapping", name)
		}
		for key := range keys {
			if !slices.Contains([]string{"test", "interval", "timeout", "retries", "start_period", "start_interval", "disable"}, key) {
				return 0, refuse("service %s: healthcheck.%s is not allowed", name, key)
			}
		}
	}
	if restart := fields["restart"]; restart != nil && !restartPolicy.MatchString(restart.Value) {
		return 0, refuse("service %s: restart policy not allowed", name)
	}
	return checkLabels("service "+name, fields["labels"], opts.LabelPrefixes)
}

func checkResources(service string, node *yaml.Node) error {
	if node == nil {
		return nil
	}
	resources, err := mapping(node, "resources")
	if err != nil {
		return refuse("service %s: deploy.resources must be a mapping", service)
	}
	for key, value := range resources {
		if key != "limits" && key != "reservations" {
			return refuse("service %s: deploy.resources.%s is not allowed", service, key)
		}
		inner, err := mapping(value, key)
		if err != nil {
			return refuse("service %s: deploy.resources.%s must be a mapping", service, key)
		}
		for field := range inner {
			if field != "cpus" && field != "memory" && field != "pids" {
				return refuse("service %s: deploy.resources.%s.%s is not allowed", service, key, field)
			}
		}
	}
	return nil
}

func checkEnvironment(service string, node *yaml.Node, references map[string]bool) error {
	// references maps each name to whether a `?` form requires it.
	addRefs := func(value string) error {
		refs, err := variableRefs(value)
		if err != nil {
			return refuse("service %s: environment contains an unsupported variable expression", service)
		}
		for name, required := range refs {
			references[name] = references[name] || required
		}
		return nil
	}
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			key, value := node.Content[i], node.Content[i+1]
			if !envName.MatchString(key.Value) {
				return refuse("service %s: environment key %q is not allowed", service, key.Value)
			}
			// A missing value makes Compose copy the variable from the host.
			if value.Kind != yaml.ScalarNode || value.Tag == "!!null" {
				return refuse("service %s: environment %s needs a value", service, key.Value)
			}
			if err := addRefs(value.Value); err != nil {
				return err
			}
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			key, value, found := strings.Cut(item.Value, "=")
			if item.Kind != yaml.ScalarNode || !found || !envName.MatchString(key) {
				return refuse("service %s: environment entries must be NAME=value", service)
			}
			if err := addRefs(value); err != nil {
				return err
			}
		}
	default:
		return refuse("service %s: environment must be a mapping or a list", service)
	}
	return nil
}

func checkServiceVolumes(service string, node *yaml.Node, declared map[string]bool) error {
	if node == nil {
		return nil
	}
	if node.Kind != yaml.SequenceNode {
		return refuse("service %s: volumes must be a list", service)
	}
	for _, item := range node.Content {
		var source string
		switch item.Kind {
		case yaml.ScalarNode:
			parts := strings.Split(item.Value, ":")
			if len(parts) < 2 || len(parts) > 3 || (len(parts) == 3 && parts[2] != "ro" && parts[2] != "rw") {
				return refuse("service %s: volume mounts must be name:/path[:ro]", service)
			}
			source = parts[0]
			if !strings.HasPrefix(parts[1], "/") {
				return refuse("service %s: volume targets must be absolute paths", service)
			}
		case yaml.MappingNode:
			fields, err := mapping(item, "volume")
			if err != nil {
				return err
			}
			for key := range fields {
				if !slices.Contains([]string{"type", "source", "target", "read_only", "volume"}, key) {
					return refuse("service %s: volume key %q is not allowed", service, key)
				}
			}
			if options := fields["volume"]; options != nil {
				extra, err := mapping(options, "volume options")
				if err != nil {
					return err
				}
				for key := range extra {
					if key != "nocopy" {
						return refuse("service %s: volume option %q is not allowed", service, key)
					}
				}
			}
			if t := fields["type"]; t == nil || t.Value != "volume" {
				return refuse("service %s: only named volumes can be mounted", service)
			}
			if fields["source"] == nil || fields["target"] == nil || !strings.HasPrefix(fields["target"].Value, "/") {
				return refuse("service %s: named volumes need a source and an absolute target", service)
			}
			source = fields["source"].Value
		default:
			return refuse("service %s: invalid volume entry", service)
		}
		if !declared[source] {
			return refuse("service %s: volume %q must be declared in this file", service, source)
		}
	}
	return nil
}

func checkServiceNetworks(service string, node *yaml.Node, declared map[string]bool) error {
	if node == nil {
		return nil
	}
	check := func(name string) error {
		if name != "default" && !declared[name] {
			return refuse("service %s: network %q must be declared in this file", service, name)
		}
		return nil
	}
	switch node.Kind {
	case yaml.SequenceNode:
		for _, item := range node.Content {
			if err := check(item.Value); err != nil {
				return err
			}
		}
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if err := check(node.Content[i].Value); err != nil {
				return err
			}
			value := node.Content[i+1]
			if value.Kind == yaml.MappingNode {
				for j := 0; j+1 < len(value.Content); j += 2 {
					if value.Content[j].Value != "aliases" {
						return refuse("service %s: network setting %q is not allowed", service, value.Content[j].Value)
					}
				}
			} else if value.Tag != "!!null" {
				return refuse("service %s: invalid network entry", service)
			}
		}
	default:
		return refuse("service %s: invalid networks", service)
	}
	return nil
}

func checkTopVolumes(node *yaml.Node, opts Options) (map[string]bool, error) {
	declared := map[string]bool{}
	if node == nil {
		return declared, nil
	}
	entries, err := mapping(node, "volumes")
	if err != nil {
		return nil, err
	}
	if len(entries) > MaxVolumes {
		return nil, refuse("at most %d volumes are allowed", MaxVolumes)
	}
	for name, value := range entries {
		if !keyName.MatchString(name) {
			return nil, refuse("volume name %q is not allowed", name)
		}
		if err := literalOnly(value); err != nil {
			return nil, refuse("volume %s: variables are only allowed in environment values", name)
		}
		if value.Tag != "!!null" {
			fields, err := mapping(value, "volume "+name)
			if err != nil {
				return nil, err
			}
			for key, field := range fields {
				switch key {
				case "name":
					if field.Kind != yaml.ScalarNode || !keyName.MatchString(field.Value) {
						return nil, refuse("volume %s: name must be a literal Docker volume name", name)
					}
				case "labels":
					if _, err := checkLabels("volume "+name, field, opts.LabelPrefixes); err != nil {
						return nil, err
					}
				default:
					// No driver, driver_opts or external: those reach host paths
					// or other stacks' data.
					return nil, refuse("volume %s: key %q is not allowed", name, key)
				}
			}
		}
		declared[name] = true
	}
	return declared, nil
}

func checkTopNetworks(node *yaml.Node, opts Options) (map[string]bool, error) {
	declared := map[string]bool{}
	if node == nil {
		return declared, nil
	}
	entries, err := mapping(node, "networks")
	if err != nil {
		return nil, err
	}
	if len(entries) > MaxNetworks {
		return nil, refuse("at most %d networks are allowed", MaxNetworks)
	}
	for name, value := range entries {
		if !keyName.MatchString(name) {
			return nil, refuse("network name %q is not allowed", name)
		}
		if err := literalOnly(value); err != nil {
			return nil, refuse("network %s: variables are only allowed in environment values", name)
		}
		if value.Tag != "!!null" {
			fields, err := mapping(value, "network "+name)
			if err != nil {
				return nil, err
			}
			for key, field := range fields {
				switch key {
				case "internal":
				case "labels":
					if _, err := checkLabels("network "+name, field, opts.LabelPrefixes); err != nil {
						return nil, err
					}
				default:
					return nil, refuse("network %s: key %q is not allowed", name, key)
				}
			}
		}
		declared[name] = true
	}
	return declared, nil
}

func checkLabels(where string, node *yaml.Node, prefixes []string) (int, error) {
	if node == nil {
		return 0, nil
	}
	check := func(key, value string) error {
		if !LabelAllowed(key, prefixes) {
			return refuse("%s: label %q is outside the approved label prefixes", where, key)
		}
		if len(value) > MaxLabelValue {
			return refuse("%s: label %q is too long", where, key)
		}
		return nil
	}
	count := 0
	switch node.Kind {
	case yaml.MappingNode:
		for i := 0; i+1 < len(node.Content); i += 2 {
			if node.Content[i+1].Kind != yaml.ScalarNode {
				return 0, refuse("%s: label values must be scalars", where)
			}
			if err := check(node.Content[i].Value, node.Content[i+1].Value); err != nil {
				return 0, err
			}
			count++
		}
	case yaml.SequenceNode:
		for _, item := range node.Content {
			key, value, _ := strings.Cut(item.Value, "=")
			if err := check(key, value); err != nil {
				return 0, err
			}
			count++
		}
	default:
		return 0, refuse("%s: invalid labels", where)
	}
	return count, nil
}

// load runs the Compose loader on the same bytes as a second, typed check and
// builds the summary.
func load(ctx context.Context, content []byte, env map[string]string, opts Options, declaredVolumes, references map[string]bool) (Summary, error) {
	summary := Summary{Services: []Service{}, Volumes: []string{}, Networks: []string{}, Variables: []string{}, Required: []string{}}
	interpolation := map[string]string{}
	for name := range references {
		if value, ok := env[name]; ok {
			interpolation[name] = value
		}
	}
	details := composetypes.ConfigDetails{
		ConfigFiles: []composetypes.ConfigFile{{Filename: "compose.yaml", Content: content}},
		Environment: interpolation,
		WorkingDir:  os.TempDir(),
	}
	project, err := composeloader.LoadWithContext(ctx, details,
		composeloader.WithSkipValidation,
		composeloader.WithProfiles([]string{"*"}),
		func(o *composeloader.Options) {
			o.SetProjectName(opts.ProjectName, true)
			o.SkipInclude = true
			o.SkipResolveEnvironment = true
			o.ResourceLoaders = nil
		})
	if err != nil {
		return summary, refuse("the Compose file cannot be loaded (check required variables)")
	}
	for _, name := range sortedServiceNames(project) {
		service := project.Services[name]
		if service.Build != nil || service.Privileged || service.NetworkMode != "" || service.Pid != "" || service.Ipc != "" || service.Uts != "" || service.UserNSMode != "" || service.Cgroup != "" || service.CgroupParent != "" || service.Runtime != "" || len(service.CapAdd) > 0 || len(service.Devices) > 0 || len(service.DeviceCgroupRules) > 0 || len(service.SecurityOpt) > 0 || len(service.VolumesFrom) > 0 || len(service.PostStart) > 0 || len(service.PreStop) > 0 || service.Provider != nil {
			return summary, refuse("service %s uses a setting outside the profile", name)
		}
		item := Service{Name: name, Image: service.Image, Ports: []string{}, Volumes: []string{}, Labels: []string{}}
		for _, port := range service.Ports {
			item.Ports = append(item.Ports, portText(port))
		}
		for _, mount := range service.Volumes {
			if mount.Type != composetypes.VolumeTypeVolume || !declaredVolumes[mount.Source] {
				return summary, refuse("service %s mounts something other than a declared volume", name)
			}
			item.Volumes = append(item.Volumes, mount.Source+":"+mount.Target)
		}
		for key := range service.Labels {
			item.Labels = append(item.Labels, key)
		}
		sort.Strings(item.Labels)
		summary.Services = append(summary.Services, item)
	}
	for key, volume := range project.Volumes {
		if bool(volume.External) || volume.Driver != "" || len(volume.DriverOpts) > 0 {
			return summary, refuse("volume %s uses a setting outside the profile", key)
		}
		summary.Volumes = append(summary.Volumes, volume.Name)
	}
	for key, network := range project.Networks {
		if bool(network.External) || network.Driver != "" || len(network.DriverOpts) > 0 {
			return summary, refuse("network %s uses a setting outside the profile", key)
		}
		summary.Networks = append(summary.Networks, network.Name)
	}
	sort.Strings(summary.Volumes)
	sort.Strings(summary.Networks)
	summary.Variables = sortedKeys(references)
	for _, name := range summary.Variables {
		if references[name] {
			summary.Required = append(summary.Required, name)
		}
	}
	return summary, nil
}

// portText writes a port the way `docker ps` does, such as
// 127.0.0.1:8080->80/tcp, or 80/tcp when nothing is published.
func portText(port composetypes.ServicePortConfig) string {
	text := fmt.Sprintf("%d/%s", port.Target, port.Protocol)
	if port.Published == "" {
		return text
	}
	text = port.Published + "->" + text
	if port.HostIP != "" {
		text = port.HostIP + ":" + text
	}
	return text
}

// Tags the Compose loader reads the same way as this check.
var plainTags = []string{"", "!!str", "!!int", "!!float", "!!bool", "!!null", "!!map", "!!seq"}

func rejectAliases(node *yaml.Node) error {
	if node.Kind == yaml.AliasNode || node.Anchor != "" {
		return refuse("YAML anchors and aliases are not allowed")
	}
	tagged := node.Style&yaml.TaggedStyle != 0
	// Plain dates resolve to !!timestamp; an explicit tag of any kind but !!str is refused.
	if (!slices.Contains(plainTags, node.Tag) && (tagged || node.Tag != "!!timestamp")) || (tagged && node.Tag != "!!str") {
		return refuse("YAML tags are not allowed")
	}
	if node.Kind == yaml.MappingNode {
		for i := 0; i < len(node.Content); i += 2 {
			if node.Content[i].Value == "<<" {
				return refuse("YAML merge keys are not allowed")
			}
		}
	}
	for _, child := range node.Content {
		if err := rejectAliases(child); err != nil {
			return err
		}
	}
	return nil
}

func literalOnly(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		refs, err := variableRefs(node.Value)
		if err != nil || len(refs) > 0 {
			return ErrPolicy
		}
		return nil
	}
	for _, child := range node.Content {
		if err := literalOnly(child); err != nil {
			return err
		}
	}
	return nil
}

func mapping(node *yaml.Node, where string) (map[string]*yaml.Node, error) {
	if node == nil || node.Kind != yaml.MappingNode {
		return nil, refuse("%s must be a mapping", where)
	}
	result := map[string]*yaml.Node{}
	for i := 0; i+1 < len(node.Content); i += 2 {
		key := node.Content[i]
		if key.Kind != yaml.ScalarNode {
			return nil, refuse("%s: keys must be plain strings", where)
		}
		if _, ok := result[key.Value]; ok {
			return nil, refuse("%s: duplicate key %q", where, key.Value)
		}
		result[key.Value] = node.Content[i+1]
	}
	return result, nil
}

func sortedKeys[T any](m map[string]T) []string {
	keys := make([]string, 0, len(m))
	for key := range m {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	return keys
}

func sortedServiceNames(project *composetypes.Project) []string {
	return sortedKeys(project.Services)
}
