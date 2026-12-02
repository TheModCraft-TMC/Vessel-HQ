package stackutils

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"path/filepath"
	"slices"
	"strings"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/docker"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/pkg/libhttp/ssrf"

	composeloader "github.com/compose-spec/compose-go/v2/loader"
	composetypes "github.com/compose-spec/compose-go/v2/types"
	dockerclient "github.com/moby/moby/client"
	"github.com/pkg/errors"
	"go.yaml.in/yaml/v3"
)

const allProfilesWildcard = "*"

type StackFileValidationConfig struct {
	Content []byte
	// AdditionalContents are the stack's override files, merged over Content in deployment order.
	AdditionalContents [][]byte
	// ValidateEachFile also validates every file on its own. Swarm deploys with the docker/cli
	// loader, which merges files differently from compose-go, so the merged project alone is
	// not what it deploys.
	ValidateEachFile bool
	SecuritySettings *portainer.EndpointSecuritySettings
	Env              map[string]string
	WorkingDir       string
	ProjectPath      string
	StackName        string
	DockerClient     *dockerclient.Client
	NetworkAccess    *NetworkAccess
}

func IsValidStackFile(ctx context.Context, config StackFileValidationConfig) error {
	configFiles := []composetypes.ConfigFile{{Content: config.Content}}
	for _, content := range config.AdditionalContents {
		configFiles = append(configFiles, composetypes.ConfigFile{Content: content})
	}

	composeConfigDetails := composetypes.ConfigDetails{
		ConfigFiles: configFiles,
		Environment: config.Env,
		WorkingDir:  config.WorkingDir,
	}

	setProjectName := func(o *composeloader.Options) {
		o.SetProjectName(config.StackName, config.StackName != "")
	}

	restrictResourceLoading := func(o *composeloader.Options) {
		if config.SecuritySettings.AllowBindMountsForRegularUsers {
			return
		}

		// `include` has its own env_file resolution that reads files directly
		// from disk, bypassing ResourceLoaders entirely, so it can't be safely
		// contained by restrictedResourceLoader below. Skipping it here keeps
		// the loader from reading included files. checkIncludeDisabled called
		// below rejects the file.
		o.SkipInclude = true

		o.ResourceLoaders = append(o.ResourceLoaders, restrictedResourceLoader{
			workingDir:  config.WorkingDir,
			projectPath: config.ProjectPath,
		})
	}

	// The deployer activates profiles from COMPOSE_PROFILES in the stack env,
	// so every service has to be validated regardless of its profile.
	allProfiles := composeloader.WithProfiles([]string{allProfilesWildcard})

	loadOptions := []func(*composeloader.Options){
		composeloader.WithSkipValidation,
		allProfiles,
		setProjectName,
		restrictResourceLoading,
	}

	if !config.SecuritySettings.AllowBindMountsForRegularUsers {
		for _, configFile := range configFiles {
			fileDetails := composeConfigDetails
			fileDetails.ConfigFiles = []composetypes.ConfigFile{configFile}

			dict, err := composeloader.LoadModelWithContext(ctx, fileDetails, loadOptions...)
			if isEmptyComposeFile(err) {
				continue
			}

			if err != nil {
				return err
			}

			if err := checkIncludeDisabled(dict); err != nil {
				return err
			}

			if err := checkEnvAndLabelFileSources(dict, config.ProjectPath); err != nil {
				return err
			}
		}
	}

	composeConfig, err := composeloader.LoadWithContext(ctx, composeConfigDetails, loadOptions...)
	if err != nil {
		return err
	}

	if err := validateProject(ctx, composeConfig, config); err != nil {
		return err
	}

	if !config.ValidateEachFile {
		return nil
	}

	eachFileOptions := append(slices.Clone(loadOptions), skipConsistencyCheck)

	for _, configFile := range configFiles {
		if err := checkSwarmFileYAML(configFile.Content); err != nil {
			return err
		}

		fileDetails := composeConfigDetails
		fileDetails.ConfigFiles = []composetypes.ConfigFile{configFile}

		project, err := composeloader.LoadWithContext(ctx, fileDetails, eachFileOptions...)
		if isEmptyComposeFile(err) {
			continue
		}

		if err != nil {
			return err
		}

		if err := validateProject(ctx, project, config); err != nil {
			return err
		}
	}

	return nil
}

// skipConsistencyCheck lets a single override file load without the image or
// network definitions it takes from the other stack files.
func skipConsistencyCheck(o *composeloader.Options) {
	o.SkipConsistencyCheck = true
}

// checkSwarmFileYAML rejects YAML that compose-go and the docker/cli loader used
// for Swarm read differently, so compose-go would validate a different stack than
// the one Swarm deploys: the `!reset` and `!override` tags, which docker/cli
// ignores while keeping the tagged value, and more than one YAML document, of
// which docker/cli reads only the first while compose-go merges them all.
func checkSwarmFileYAML(content []byte) error {
	decoder := yaml.NewDecoder(bytes.NewReader(content))

	for documents := 0; ; documents++ {
		var document yaml.Node
		if err := decoder.Decode(&document); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}

			return err
		}

		if documents > 0 {
			return fmt.Errorf("line %d: multiple YAML documents are not supported in Swarm stack files", document.Line)
		}

		if err := checkNodeMergeTags(&document); err != nil {
			return err
		}
	}
}

func checkNodeMergeTags(node *yaml.Node) error {
	if node.Tag == "!reset" || node.Tag == "!override" {
		return fmt.Errorf("line %d: the %s tag is not supported in Swarm stack files", node.Line, node.Tag)
	}

	for _, child := range node.Content {
		if err := checkNodeMergeTags(child); err != nil {
			return err
		}
	}

	return nil
}

// isEmptyComposeFile reports whether compose-go rejected a file for having no
// content, such as an override holding only comments or `!reset` tags.
func isEmptyComposeFile(err error) bool {
	return err != nil && err.Error() == "empty compose file"
}

func validateProject(ctx context.Context, composeConfig *composetypes.Project, config StackFileValidationConfig) error {
	if !config.SecuritySettings.AllowBindMountsForRegularUsers {
		for volumeKey, volumeConfig := range composeConfig.Volumes {
			if docker.IsBindMount(docker.MountDescriptor{Driver: volumeConfig.Driver, DriverOpts: volumeConfig.DriverOpts}) {
				return fmt.Errorf("volume %q: bind-mount disabled for non administrator users", volumeKey)
			}

			if config.DockerClient == nil {
				return fmt.Errorf("volume %q: unable to verify bind-mount status without a Docker client", volumeKey)
			}

			isBind, err := docker.InspectVolumeIsBindMount(ctx, config.DockerClient, volumeConfig.Name)
			if err != nil {
				return err
			}

			if isBind {
				return fmt.Errorf("volume %q: bind-mount disabled for non administrator users", volumeKey)
			}
		}

		for name, configObj := range composeConfig.Configs {
			if err := checkFileObjectSource("config", name, configObj.File, config.ProjectPath); err != nil {
				return err
			}
		}

		for name, secret := range composeConfig.Secrets {
			if err := checkFileObjectSource("secret", name, secret.File, config.ProjectPath); err != nil {
				return err
			}
		}
	}

	for _, service := range composeConfig.Services {
		if !config.SecuritySettings.AllowBindMountsForRegularUsers {
			if len(service.VolumesFrom) > 0 || service.UseAPISocket {
				return errors.New("bind-mount disabled for non administrator users")
			}

			for _, volume := range service.Volumes {
				if docker.IsBindMount(docker.MountDescriptor{Type: volume.Type}) {
					return errors.New("bind-mount disabled for non administrator users")
				}
			}

			if service.Build != nil {
				if err := checkBuildContextSource(service.Name, service.Build.Context, config.ProjectPath); err != nil {
					return err
				}

				if err := checkDockerfileSource(service.Name, service.Build.Context, service.Build.Dockerfile, config.ProjectPath); err != nil {
					return err
				}

				for name, buildContext := range service.Build.AdditionalContexts {
					if err := checkBuildContextSource(service.Name+"."+name, buildContext, config.ProjectPath); err != nil {
						return err
					}
				}

				for _, sshKey := range service.Build.SSH {
					if err := checkFileObjectSource("build ssh", service.Name+"."+sshKey.ID, sshKey.Path, config.ProjectPath); err != nil {
						return err
					}
				}
			}

			if service.Develop != nil {
				for _, trigger := range service.Develop.Watch {
					if err := checkFileObjectSource("develop watch", service.Name, trigger.Path, config.ProjectPath); err != nil {
						return err
					}
				}
			}
		}

		if !config.SecuritySettings.AllowPrivilegedModeForRegularUsers && service.Privileged {
			return errors.New("privileged mode disabled for non administrator users")
		}

		if !config.SecuritySettings.AllowHostNamespaceForRegularUsers && service.Pid == "host" {
			return errors.New("pid host disabled for non administrator users")
		}

		if !config.SecuritySettings.AllowDeviceMappingForRegularUsers && len(service.Devices) > 0 {
			return errors.New("device mapping disabled for non administrator users")
		}

		if !config.SecuritySettings.AllowSysctlSettingForRegularUsers && len(service.Sysctls) > 0 {
			return errors.New("sysctl setting disabled for non administrator users")
		}

		if !config.SecuritySettings.AllowSecurityOptForRegularUsers && len(service.SecurityOpt) > 0 {
			return errors.New("security-opt setting disabled for non administrator users")
		}

		if !config.SecuritySettings.AllowContainerCapabilitiesForRegularUsers && (len(service.CapAdd) > 0 || len(service.CapDrop) > 0) {
			return errors.New("container capabilities disabled for non administrator users")
		}
	}

	return authorizeStackNetworks(ctx, composeConfig, config)
}

func authorizeStackNetworks(ctx context.Context, project *composetypes.Project, config StackFileValidationConfig) error {
	if config.NetworkAccess != nil && config.NetworkAccess.Unrestricted {
		return nil
	}

	var existingNetworks, stackNetworks []string

	for _, net := range project.Networks {
		if net.External {
			existingNetworks = append(existingNetworks, net.Name)

			continue
		}

		stackNetworks = append(stackNetworks, net.Name)
	}

	for _, service := range project.Services {
		existingNetworks = append(existingNetworks, service.NetworkMode)

		if service.Build != nil {
			existingNetworks = append(existingNetworks, service.Build.Network)
		}
	}

	existingNetworks = ReferencedNetworkNames(existingNetworks)
	stackNetworks = ReferencedNetworkNames(stackNetworks)

	if len(existingNetworks) == 0 && len(stackNetworks) == 0 {
		return nil
	}

	if config.NetworkAccess == nil {
		return errors.New("unable to verify network access without network access information")
	}

	if config.DockerClient == nil {
		return errors.New("unable to verify network access without a Docker client")
	}

	if err := config.NetworkAccess.AuthorizeNetworks(ctx, config.DockerClient, existingNetworks, false); err != nil {
		return err
	}

	return config.NetworkAccess.AuthorizeNetworks(ctx, config.DockerClient, stackNetworks, true)
}

func checkBuildContextSource(name, buildContext, projectPath string) error {
	if !filepath.IsAbs(buildContext) {
		return nil
	}

	return checkFileObjectSource("build context", name, buildContext, projectPath)
}

func checkDockerfileSource(name, buildContext, dockerfile, projectPath string) error {
	if dockerfile == "" {
		return nil
	}

	if !filepath.IsAbs(dockerfile) {
		if !filepath.IsAbs(buildContext) {
			return nil
		}

		// filesystem.JoinPaths would jail the result inside buildContext, hiding a real
		// escape instead of catching it: Docker resolves a relative dockerfile the same
		// unjailed way at build time, so this join must mirror that to detect it.
		dockerfile = filepath.Join(buildContext, dockerfile) //nolint:forbidigo
	}

	return checkFileObjectSource("build dockerfile", name, dockerfile, projectPath)
}

func checkIncludeDisabled(dict map[string]any) error {
	if _, ok := dict["include"]; ok {
		return errors.New("include is disabled for non administrator users")
	}

	return nil
}

func checkEnvAndLabelFileSources(dict map[string]any, projectPath string) error {
	services, _ := dict["services"].(map[string]any)

	for name, s := range services {
		service, ok := s.(map[string]any)
		if !ok {
			continue
		}

		for _, entry := range toAnySlice(service["env_file"]) {
			entryMap, ok := entry.(map[string]any)
			if !ok {
				continue
			}

			path, _ := entryMap["path"].(string)
			if err := checkFileObjectSource("env_file", name, path, projectPath); err != nil {
				return err
			}
		}

		for _, entry := range toAnySlice(service["label_file"]) {
			path, _ := entry.(string)
			if err := checkFileObjectSource("label_file", name, path, projectPath); err != nil {
				return err
			}
		}
	}

	return nil
}

func toAnySlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// restrictedResourceLoader intercepts compose-go's resolution of `extends.file`
// references (`include` is rejected outright, see checkIncludeDisabled). The
// extended file is read and merged into the compose model while the file is
// being parsed, before any of the checks above ever run, so it is blocked
// here instead: at the point compose-go resolves the path to a local file,
// ahead of reading its content.
type restrictedResourceLoader struct {
	workingDir  string
	projectPath string
}

func (restrictedResourceLoader) Accept(_ string) bool {
	return true
}

func (r restrictedResourceLoader) Load(_ context.Context, p string) (string, error) {
	abs := p
	if !filepath.IsAbs(abs) {
		abs = filesystem.JoinPaths(r.workingDir, abs)
	}

	if err := checkFileObjectSource("include/extends", p, abs, r.projectPath); err != nil {
		return "", err
	}

	return abs, nil
}

func (r restrictedResourceLoader) Dir(originalPath string) string {
	abs := originalPath
	if !filepath.IsAbs(abs) {
		abs = filesystem.JoinPaths(r.workingDir, abs)
	}

	abs = filepath.Dir(abs)

	rel, err := filepath.Rel(r.workingDir, abs)
	if err != nil {
		return abs
	}

	return rel
}

func checkFileObjectSource(kind, name, file, projectPath string) error {
	if file == "" {
		return nil
	}

	if projectPath == "" {
		return fmt.Errorf("%s %q: reading a file from the host is disabled for non administrator users", kind, name)
	}

	rel, err := filepath.Rel(filepath.Clean(projectPath), filepath.Clean(file))
	if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%s %q: reading a file from the host is disabled for non administrator users", kind, name)
	}

	return nil
}

// ValidateComposeURLs loads the stack files as one project and checks that every
// external URL (build contexts and image registry hostnames) is permitted by the
// active SSRF policy. It is a no-op when SSRF protection is disabled.
func ValidateComposeURLs(ctx context.Context, stack *portainer.Stack, fileService portainer.FileService) error {
	if !ssrf.IsEnabled() {
		return nil
	}

	env, err := buildValidationEnv(stack)
	if err != nil {
		return errors.Wrap(err, "failed to build stack environment variables")
	}

	workingDir := filesystem.JoinPaths(stack.ProjectPath, path.Dir(stack.EntryPoint))

	var contents [][]byte

	for _, file := range GetStackFilePaths(stack, false) {
		stackContent, err := fileService.GetFileContent(stack.ProjectPath, file)
		if err != nil {
			return errors.Wrap(err, "failed to get stack file content")
		}

		contents = append(contents, stackContent)
	}

	if err := checkComposeFileURLs(ctx, contents, env, workingDir); err != nil {
		return errors.Wrap(err, "stack file contains a URL blocked by the SSRF policy")
	}

	if stack.Type != portainer.DockerSwarmStack {
		return nil
	}

	for _, content := range contents {
		if err := checkSwarmFileYAML(content); err != nil {
			return errors.Wrap(err, "stack file cannot be checked against the SSRF policy")
		}

		if err := checkComposeFileURLs(ctx, [][]byte{content}, env, workingDir, skipConsistencyCheck); err != nil && !isEmptyComposeFile(err) {
			return errors.Wrap(err, "stack file contains a URL blocked by the SSRF policy")
		}
	}

	return nil
}

// ValidateEdgeStackComposeContent checks that every external URL in an edge
// stack's Compose file is permitted by the active SSRF policy. It is a no-op
// when SSRF protection is disabled or the deployment type is not compose.
func ValidateEdgeStackComposeContent(ctx context.Context, deploymentType portainer.EdgeStackDeploymentType, content []byte) error {
	if !ssrf.IsEnabled() || deploymentType != portainer.EdgeStackDeploymentCompose {
		return nil
	}

	if err := checkComposeFileURLs(ctx, [][]byte{content}, nil, ""); err != nil {
		return errors.Wrap(err, "stack file contains a URL blocked by the SSRF policy")
	}

	return nil
}

func checkComposeFileURLs(ctx context.Context, contents [][]byte, env map[string]string, workingDir string, extraOptions ...func(*composeloader.Options)) error {
	configFiles := make([]composetypes.ConfigFile, 0, len(contents))
	for _, content := range contents {
		configFiles = append(configFiles, composetypes.ConfigFile{Content: content})
	}

	composeConfigDetails := composetypes.ConfigDetails{
		ConfigFiles: configFiles,
		Environment: env,
		WorkingDir:  workingDir,
	}

	loadOptions := append([]func(*composeloader.Options){
		composeloader.WithSkipValidation,
		composeloader.WithProfiles([]string{allProfilesWildcard}),
	}, extraOptions...)

	composeConfig, err := composeloader.LoadWithContext(ctx, composeConfigDetails, loadOptions...)
	if err != nil {
		return err
	}

	for _, service := range composeConfig.Services {
		if service.Build != nil {
			buildCtx := service.Build.Context
			if strings.HasPrefix(buildCtx, "http://") || strings.HasPrefix(buildCtx, "https://") {
				if err := ssrf.CheckURL(ctx, buildCtx); err != nil {
					return fmt.Errorf("service %q: build context URL blocked: %w", service.Name, err)
				}
			}
		}

		if service.Image != "" {
			if registry := extractImageRegistry(service.Image); registry != "" {
				if err := ssrf.CheckURL(ctx, "https://"+registry); err != nil {
					return fmt.Errorf("service %q: image registry %q blocked: %w", service.Name, registry, err)
				}
			}
		}
	}

	return nil
}

// extractImageRegistry returns the registry hostname from an OCI image reference,
// or an empty string if the image resolves to Docker Hub (no explicit registry).
func extractImageRegistry(imageRef string) string {
	ref, _, _ := strings.Cut(imageRef, "@")

	first, _, hasSlash := strings.Cut(ref, "/")
	if !hasSlash {
		return ""
	}

	if strings.ContainsAny(first, ".:") || first == "localhost" {
		return first
	}

	return ""
}

func ValidateStackFiles(ctx context.Context, stack *portainer.Stack, securitySettings *portainer.EndpointSecuritySettings, fileService portainer.FileService, dockerClient *dockerclient.Client, networkAccess *NetworkAccess) error {
	env, err := buildValidationEnv(stack)
	if err != nil {
		return errors.Wrap(err, "failed to build stack environment variables")
	}

	workingDir := filesystem.JoinPaths(stack.ProjectPath, path.Dir(stack.EntryPoint))

	var contents [][]byte

	for _, file := range GetStackFilePaths(stack, false) {
		stackContent, err := fileService.GetFileContent(stack.ProjectPath, file)
		if err != nil {
			return errors.Wrap(err, "failed to get stack file content")
		}

		contents = append(contents, stackContent)
	}

	if err := IsValidStackFile(ctx, StackFileValidationConfig{
		Content:            contents[0],
		AdditionalContents: contents[1:],
		ValidateEachFile:   stack.Type == portainer.DockerSwarmStack,
		SecuritySettings:   securitySettings,
		Env:                env,
		WorkingDir:         workingDir,
		ProjectPath:        stack.ProjectPath,
		StackName:          stack.Name,
		DockerClient:       dockerClient,
		NetworkAccess:      networkAccess,
	}); err != nil {
		return errors.Wrap(err, "stack config file is invalid")
	}

	return nil
}
