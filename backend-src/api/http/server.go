package http

import (
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"time"

	"github.com/pkg/errors"
	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/adminmonitor"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/docker"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/gitops/discovery"
	gitopsruns "github.com/portainer/portainer/api/gitops/runs"
	"github.com/portainer/portainer/api/gitops/scheduling"
	"github.com/portainer/portainer/api/gitops/secretsync"
	"github.com/portainer/portainer/api/http/csrf"
	"github.com/portainer/portainer/api/http/handler"
	"github.com/portainer/portainer/api/http/handler/auth"
	"github.com/portainer/portainer/api/http/handler/backup"
	"github.com/portainer/portainer/api/http/handler/customtemplates"
	dockerhandler "github.com/portainer/portainer/api/http/handler/docker"
	"github.com/portainer/portainer/api/http/handler/edgegroups"
	"github.com/portainer/portainer/api/http/handler/edgejobs"
	"github.com/portainer/portainer/api/http/handler/edgestacks"
	"github.com/portainer/portainer/api/http/handler/endpointedge"
	"github.com/portainer/portainer/api/http/handler/endpointgroups"
	"github.com/portainer/portainer/api/http/handler/endpointproxy"
	"github.com/portainer/portainer/api/http/handler/endpoints"
	"github.com/portainer/portainer/api/http/handler/file"
	"github.com/portainer/portainer/api/http/handler/gitops"
	"github.com/portainer/portainer/api/http/handler/helm"
	kubehandler "github.com/portainer/portainer/api/http/handler/kubernetes"
	"github.com/portainer/portainer/api/http/handler/ldap"
	"github.com/portainer/portainer/api/http/handler/motd"
	"github.com/portainer/portainer/api/http/handler/nativeextensions"
	"github.com/portainer/portainer/api/http/handler/registries"
	"github.com/portainer/portainer/api/http/handler/resourcecontrols"
	"github.com/portainer/portainer/api/http/handler/roles"
	"github.com/portainer/portainer/api/http/handler/settings"
	sslhandler "github.com/portainer/portainer/api/http/handler/ssl"
	"github.com/portainer/portainer/api/http/handler/stacks"
	"github.com/portainer/portainer/api/http/handler/storybook"
	"github.com/portainer/portainer/api/http/handler/system"
	"github.com/portainer/portainer/api/http/handler/tags"
	"github.com/portainer/portainer/api/http/handler/teammemberships"
	"github.com/portainer/portainer/api/http/handler/teams"
	"github.com/portainer/portainer/api/http/handler/templates"
	"github.com/portainer/portainer/api/http/handler/upload"
	"github.com/portainer/portainer/api/http/handler/useractivity"
	"github.com/portainer/portainer/api/http/handler/users"
	"github.com/portainer/portainer/api/http/handler/webhooks"
	"github.com/portainer/portainer/api/http/handler/websocket"
	"github.com/portainer/portainer/api/http/middlewares"
	"github.com/portainer/portainer/api/http/offlinegate"
	"github.com/portainer/portainer/api/http/proxy"
	"github.com/portainer/portainer/api/http/proxy/factory/kubernetes"
	"github.com/portainer/portainer/api/http/security"
	"github.com/portainer/portainer/api/internal/authorization"
	edgestackservice "github.com/portainer/portainer/api/internal/edge/edgestacks"
	"github.com/portainer/portainer/api/internal/snapshot"
	"github.com/portainer/portainer/api/internal/ssl"
	"github.com/portainer/portainer/api/internal/upgrade"
	k8s "github.com/portainer/portainer/api/kubernetes"
	"github.com/portainer/portainer/api/kubernetes/cli"
	motdservice "github.com/portainer/portainer/api/motd"
	extensiondomain "github.com/portainer/portainer/api/nativeextensions"
	extensiondelivery "github.com/portainer/portainer/api/nativeextensions/delivery"
	extensionrpc "github.com/portainer/portainer/api/nativeextensions/rpc"
	extensiontopology "github.com/portainer/portainer/api/nativeextensions/topology"
	"github.com/portainer/portainer/api/pendingactions"
	"github.com/portainer/portainer/api/platform"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/teardown"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	"github.com/portainer/portainer/api/webhookgateway"
	libhelmtypes "github.com/portainer/portainer/pkg/libhelm/types"

	"github.com/rs/zerolog/log"
)

// Server holds the dependencies needed by the HTTP layer. These fields are
// filled in by buildServer; this is manual dependency injection.
// Server implements the portainer.Server interface.
type Server struct {
	AuthorizationService        *authorization.Service
	BindAddress                 string
	BindAddressHTTPS            string
	CSP                         bool
	HTTPEnabled                 bool
	AssetsPath                  string
	Status                      *portainer.Status
	ReverseTunnelService        portainer.ReverseTunnelService
	ComposeStackManager         portainer.ComposeStackManager
	CryptoService               portainer.CryptoService
	EdgeStacksService           *edgestackservice.Service
	SignatureService            portainer.DigitalSignatureService
	SnapshotService             portainer.SnapshotService
	FileService                 portainer.FileService
	DataStore                   dataservices.DataStore
	GitService                  portainer.GitService
	APIKeyService               apikey.APIKeyService
	JWTService                  portainer.JWTService
	LDAPService                 portainer.LDAPService
	OAuthService                portainer.OAuthService
	SwarmStackManager           portainer.SwarmStackManager
	ProxyManager                *proxy.Manager
	KubernetesTokenCacheManager *kubernetes.TokenCacheManager
	KubeClusterAccessService    k8s.KubeClusterAccessService
	Handler                     *handler.Handler
	SSLService                  *ssl.Service
	DockerClientFactory         *dockerclient.ClientFactory
	KubernetesClientFactory     *cli.ClientFactory
	KubernetesDeployer          portainer.KubernetesDeployer
	HelmPackageManager          libhelmtypes.HelmPackageManager
	SourceScheduler             *scheduling.SourceScheduler
	ShutdownTrigger             context.CancelFunc
	StackDeployer               deployments.StackDeployer
	UpdateHistory               *updatehistory.Recorder
	DeployHistory               *deployhistory.Recorder
	SecretSync                  *secretsync.Reconciler
	ExtensionHubURL             string
	UpgradeService              upgrade.Service
	AdminCreationDone           chan struct{}
	PendingActionsService       *pendingactions.PendingActionsService
	PlatformService             platform.Service
	PullLimitCheckDisabled      bool
	TrustedOrigins              []string
	SetupToken                  string
}

// Start starts the HTTP server
func (server *Server) Start(ctx context.Context) error {
	extensionConfig, err := extensionrpc.ConfigFromEnvironment()
	if err != nil {
		return err
	}
	if extensionConfig.Address != "" {
		extensionCtx, stopExtensions := context.WithCancel(ctx)
		defer stopExtensions()
		result, err := extensionrpc.Start(extensionCtx, extensionConfig, func(ctx context.Context, id string) (extensiondomain.Record, error) {
			if err := ctx.Err(); err != nil {
				return extensiondomain.Record{}, err
			}
			records, err := server.DataStore.NativeExtension().ReadAll(func(r extensiondomain.Record) bool { return r.Manifest.ID == id })
			if err != nil {
				return extensiondomain.Record{}, err
			}
			if len(records) != 1 {
				return extensiondomain.Record{}, errors.New("extension registration unavailable")
			}
			return records[0], nil
		}, func(ctx context.Context, id int) (extensionrpc.Environment, error) {
			if err := ctx.Err(); err != nil {
				return extensionrpc.Environment{}, err
			}
			endpoint, err := server.DataStore.Endpoint().Endpoint(portainer.EndpointID(id))
			if server.DataStore.IsErrObjectNotFound(err) {
				return extensionrpc.Environment{}, extensionrpc.ErrEnvironmentNotFound
			}
			if err != nil {
				return extensionrpc.Environment{}, err
			}
			return extensionrpc.Environment{ID: int64(endpoint.ID), Name: endpoint.Name, Type: int32(endpoint.Type), Status: int32(endpoint.Status)}, nil
		}, func(ctx context.Context, event extensionrpc.AccessEvent) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			payload, err := json.Marshal(event)
			if err != nil {
				return err
			}
			action := "extension.grpc.denied"
			if event.Outcome == "allowed" {
				action = "extension.grpc.read"
			} else if event.Outcome == "failed" {
				action = "extension.grpc.failed"
			}
			return server.DataStore.ActivityLog().Create(&portainer.ActivityLog{Timestamp: time.Now().Unix(), Username: "extension:" + event.ExtensionID, Action: action, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(payload)})
		}, extensionrpc.StorageServices{Notes: extensionrpc.NewNoteStorage(server.DataStore), Settings: extensionrpc.NewSettingsStorage(server.DataStore)})
		if err != nil {
			return errors.Wrap(err, "unable to start native extension gRPC")
		}
		go func() {
			err := <-result
			if extensionCtx.Err() == nil {
				log.Error().Err(err).Msg("native extension gRPC listener stopped unexpectedly")
				if server.ShutdownTrigger != nil {
					server.ShutdownTrigger()
				}
			}
		}()
	}

	kubernetesTokenCacheManager := server.KubernetesTokenCacheManager

	// Shared security helpers are created once and passed to every route group.
	requestBouncer := security.NewRequestBouncer(ctx, server.DataStore, server.JWTService, server.APIKeyService)
	if !server.CSP {
		requestBouncer.DisableCSP()
	}

	rateLimiter := security.NewRateLimiter(10, 1*time.Second, 1*time.Hour, nil)
	offlineGate := offlinegate.NewOfflineGate()

	passwordStrengthChecker := security.NewPasswordStrengthChecker(server.DataStore.Settings())

	var authHandler = auth.NewHandler(requestBouncer, rateLimiter, passwordStrengthChecker, server.KubernetesClientFactory)
	authHandler.DataStore = server.DataStore
	authHandler.CryptoService = server.CryptoService
	authHandler.JWTService = server.JWTService
	authHandler.LDAPService = server.LDAPService
	authHandler.ProxyManager = server.ProxyManager
	authHandler.KubernetesTokenCacheManager = kubernetesTokenCacheManager
	authHandler.OAuthService = server.OAuthService

	adminMonitor := adminmonitor.New(5*time.Minute, server.DataStore)
	adminMonitor.Start(ctx)

	var backupHandler = backup.NewHandler(
		requestBouncer,
		server.DataStore,
		offlineGate,
		server.FileService.GetDatastorePath(),
		server.ShutdownTrigger,
		adminMonitor,
	)
	backupHandler.SetupToken = server.SetupToken

	var roleHandler = roles.NewHandler(requestBouncer)
	roleHandler.DataStore = server.DataStore

	var customTemplatesHandler = customtemplates.NewHandler(requestBouncer, server.DataStore, server.FileService, server.GitService)

	var edgeGroupsHandler = edgegroups.NewHandler(requestBouncer)
	edgeGroupsHandler.DataStore = server.DataStore
	edgeGroupsHandler.ReverseTunnelService = server.ReverseTunnelService

	var edgeJobsHandler = edgejobs.NewHandler(requestBouncer)
	edgeJobsHandler.DataStore = server.DataStore
	edgeJobsHandler.FileService = server.FileService
	edgeJobsHandler.ReverseTunnelService = server.ReverseTunnelService

	var edgeStacksHandler = edgestacks.NewHandler(requestBouncer, server.DataStore, server.EdgeStacksService)
	edgeStacksHandler.FileService = server.FileService
	edgeStacksHandler.GitService = server.GitService
	edgeStacksHandler.KubernetesDeployer = server.KubernetesDeployer

	var endpointHandler = endpoints.NewHandler(requestBouncer)
	endpointHandler.DataStore = server.DataStore
	endpointHandler.FileService = server.FileService
	endpointHandler.ProxyManager = server.ProxyManager
	endpointHandler.SnapshotService = server.SnapshotService
	endpointHandler.K8sClientFactory = server.KubernetesClientFactory
	endpointHandler.DockerClientFactory = server.DockerClientFactory
	endpointHandler.UpdateHistory = server.UpdateHistory
	endpointHandler.ReverseTunnelService = server.ReverseTunnelService
	endpointHandler.ComposeStackManager = server.ComposeStackManager
	endpointHandler.AuthorizationService = server.AuthorizationService
	endpointHandler.BindAddress = server.BindAddress
	endpointHandler.BindAddressHTTPS = server.BindAddressHTTPS
	endpointHandler.PendingActionsService = server.PendingActionsService
	endpointHandler.PullLimitCheckDisabled = server.PullLimitCheckDisabled

	var endpointEdgeHandler = endpointedge.NewHandler(requestBouncer, server.DataStore, server.FileService, server.ReverseTunnelService)

	var endpointGroupHandler = endpointgroups.NewHandler(requestBouncer)
	endpointGroupHandler.AuthorizationService = server.AuthorizationService
	endpointGroupHandler.DataStore = server.DataStore
	endpointGroupHandler.PendingActionsService = server.PendingActionsService

	var endpointProxyHandler = endpointproxy.NewHandler(requestBouncer)
	endpointProxyHandler.DataStore = server.DataStore
	endpointProxyHandler.ProxyManager = server.ProxyManager
	endpointProxyHandler.ReverseTunnelService = server.ReverseTunnelService

	var kubernetesHandler = kubehandler.NewHandler(requestBouncer, server.AuthorizationService, server.DataStore, server.JWTService, server.KubeClusterAccessService, server.KubernetesClientFactory, nil)

	containerService := docker.NewContainerService(server.DockerClientFactory, server.DataStore)

	var dockerHandler = dockerhandler.NewHandler(requestBouncer, server.AuthorizationService, server.DataStore, server.DockerClientFactory, containerService, server.UpdateHistory)
	dockerHandler.Start(ctx)

	var fileHandler = file.NewHandler(filesystem.JoinPaths(server.AssetsPath, "public"), server.CSP, adminMonitor.WasInstanceDisabled)

	var endpointHelmHandler = helm.NewHandler(requestBouncer, server.DataStore, server.JWTService, server.KubernetesDeployer, server.HelmPackageManager, server.KubeClusterAccessService)

	var gitOperationHandler = gitops.NewHandler(requestBouncer, server.DataStore, server.GitService, server.FileService, server.KubernetesClientFactory, server.SourceScheduler)

	var helmTemplatesHandler = helm.NewTemplateHandler(requestBouncer, server.HelmPackageManager)

	var ldapHandler = ldap.NewHandler(requestBouncer)
	ldapHandler.DataStore = server.DataStore
	ldapHandler.FileService = server.FileService
	ldapHandler.LDAPService = server.LDAPService

	motdSvc := motdservice.NewService(portainer.MessageOfTheDayURL)

	var motdHandler = motd.NewHandler(requestBouncer, motdSvc)

	var registryHandler = registries.NewHandler(requestBouncer)
	registryHandler.DataStore = server.DataStore
	registryHandler.FileService = server.FileService
	registryHandler.ProxyManager = server.ProxyManager
	registryHandler.K8sClientFactory = server.KubernetesClientFactory

	var resourceControlHandler = resourcecontrols.NewHandler(requestBouncer)
	resourceControlHandler.DataStore = server.DataStore

	nativeExtensionsHandler := nativeextensions.NewHandler(requestBouncer)
	nativeExtensionsHandler.DataStore = server.DataStore
	nativeExtensionsHandler.FileService = server.FileService
	nativeExtensionsHandler.HubURL = server.ExtensionHubURL
	nativeExtensionsHandler.AuthorizeUser = func(ctx context.Context, user, env, stack int) error {
		return extensiontopology.AuthorizeUser(ctx, server.DataStore, user, env, stack)
	}
	brokerCtx, stopBroker := context.WithCancel(ctx)
	defer stopBroker()
	nativeExtensionsHandler.Broker, err = extensionrpc.NewInternalBroker(brokerCtx, func(ctx context.Context, id string) (extensiondomain.Record, error) {
		if err := ctx.Err(); err != nil {
			return extensiondomain.Record{}, err
		}
		records, err := server.DataStore.NativeExtension().ReadAll(func(r extensiondomain.Record) bool { return r.Manifest.ID == id })
		if err != nil {
			return extensiondomain.Record{}, err
		}
		if len(records) != 1 {
			return extensiondomain.Record{}, errors.New("extension registration unavailable")
		}
		return records[0], nil
	}, func(ctx context.Context, env, stack int) (extensiontopology.Graph, error) {
		return extensiontopology.ReadDocker(ctx, server.DataStore, server.DockerClientFactory, env, stack)
	}, nativeExtensionsHandler.AuthorizeUser, func(ctx context.Context, event extensionrpc.AccessEvent) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		payload, err := json.Marshal(event)
		if err != nil {
			return err
		}
		action := "extension.grpc.denied"
		if event.Outcome == "allowed" {
			action = "extension.grpc.read"
		} else if event.Outcome == "failed" {
			action = "extension.grpc.failed"
		}
		return server.DataStore.ActivityLog().Create(&portainer.ActivityLog{Timestamp: time.Now().Unix(), Username: "extension:" + event.ExtensionID, Action: action, Context: "native-extensions", Payload: base64.StdEncoding.EncodeToString(payload)})
	}, func(ctx context.Context, env, stack int) (extensiontopology.Graph, error) {
		return extensiontopology.ReadDockerTraffic(ctx, server.DataStore, server.DockerClientFactory, env, stack)
	})
	if err != nil {
		return errors.Wrap(err, "cannot start internal extension gRPC broker")
	}

	var settingsHandler = settings.NewHandler(requestBouncer)
	settingsHandler.DataStore = server.DataStore
	settingsHandler.FileService = server.FileService
	settingsHandler.JWTService = server.JWTService
	settingsHandler.LDAPService = server.LDAPService
	settingsHandler.SnapshotService = server.SnapshotService
	settingsHandler.SetupTokenRequired = server.SetupToken != ""

	var sslHandler = sslhandler.NewHandler(requestBouncer)
	sslHandler.SSLService = server.SSLService

	teardownService := teardown.NewService(server.FileService, server.SwarmStackManager, server.ComposeStackManager, server.StackDeployer, server.KubernetesDeployer)
	var stackHandler = stacks.NewHandler(requestBouncer, teardownService)
	stackHandler.DataStore = server.DataStore
	stackHandler.DockerClientFactory = server.DockerClientFactory
	stackHandler.FileService = server.FileService
	stackHandler.KubernetesClientFactory = server.KubernetesClientFactory
	stackHandler.KubernetesDeployer = server.KubernetesDeployer
	stackHandler.GitService = server.GitService
	stackHandler.SourceScheduler = server.SourceScheduler
	stackHandler.SwarmStackManager = server.SwarmStackManager
	stackHandler.ComposeStackManager = server.ComposeStackManager
	stackHandler.StackDeployer = server.StackDeployer
	stackHandler.UpdateHistory = server.UpdateHistory
	stackHandler.DeployHistory = server.DeployHistory
	stackHandler.SecretSync = server.SecretSync
	nativeExtensionsHandler.Redeploy = stackHandler.RedeployFromExtension
	repositoryDiscovery := discovery.NewService(server.DataStore, server.GitService, stackHandler)
	gitOperationHandler.Sources.Discovery = repositoryDiscovery
	runRecorder := gitopsruns.NewRecorder(server.DataStore)
	repositoryDiscovery.Runs = runRecorder
	server.SourceScheduler.SetRunRecorder(runRecorder.Sync)
	server.SourceScheduler.SetDiscover(func(ctx context.Context, sourceID portainer.SourceID) error {
		return repositoryDiscovery.Run(ctx, sourceID, portainer.StackDeploymentTriggerGitOps)
	})
	nativeExtensionsHandler.ComposeStacks = stackHandler
	nativeExtensionsHandler.LabelsRead = func(ctx context.Context, env, stack int, prefixes []string) (extensiondelivery.LabelSnapshot, error) {
		return extensiondelivery.ReadLabels(ctx, server.DataStore, server.DockerClientFactory, env, stack, prefixes)
	}
	nativeExtensionsHandler.AuthorizeEnvironment = func(ctx context.Context, user, env int) error {
		return extensiontopology.AuthorizeAdminEnvironment(ctx, server.DataStore, user, env)
	}
	nativeExtensionsHandler.DeliveryRead = func(ctx context.Context, env, stack int, checkImages bool) (extensiondelivery.Snapshot, error) {
		if checkImages {
			return extensiondelivery.ReadImages(ctx, server.DataStore, server.DockerClientFactory, server.UpdateHistory, env, stack)
		}
		return extensiondelivery.Read(ctx, server.DataStore, env, stack)
	}
	nativeExtensionsHandler.StartImageAutomation(ctx)

	var storybookHandler = storybook.NewHandler(server.AssetsPath)

	var tagHandler = tags.NewHandler(requestBouncer)
	tagHandler.DataStore = server.DataStore

	var teamHandler = teams.NewHandler(requestBouncer)
	teamHandler.DataStore = server.DataStore
	teamHandler.K8sClientFactory = server.KubernetesClientFactory

	var teamMembershipHandler = teammemberships.NewHandler(requestBouncer)
	teamMembershipHandler.DataStore = server.DataStore
	teamMembershipHandler.K8sClientFactory = server.KubernetesClientFactory

	system.StartVersionCheckService(ctx, portainer.VersionCheckURL)

	var systemHandler = system.NewHandler(requestBouncer,
		server.Status,
		server.DataStore,
		server.PlatformService,
		server.UpgradeService)

	var templatesHandler = templates.NewHandler(requestBouncer)
	templatesHandler.DataStore = server.DataStore
	templatesHandler.FileService = server.FileService
	templatesHandler.GitService = server.GitService

	var uploadHandler = upload.NewHandler(requestBouncer)
	uploadHandler.FileService = server.FileService

	var userHandler = users.NewHandler(requestBouncer, rateLimiter, server.APIKeyService, passwordStrengthChecker)
	userHandler.DataStore = server.DataStore
	userHandler.CryptoService = server.CryptoService
	userHandler.AdminCreationDone = server.AdminCreationDone
	userHandler.FileService = server.FileService
	userHandler.SetupToken = server.SetupToken
	userHandler.AuthorizationService = server.AuthorizationService
	userHandler.K8sClientFactory = server.KubernetesClientFactory

	var userActivityHandler = useractivity.NewHandler(requestBouncer, server.DataStore)

	var websocketHandler = websocket.NewHandler(server.KubernetesTokenCacheManager, requestBouncer)
	nativeExtensionsHandler.PublishSafetyTrip = websocketHandler.PublishMutation
	requestBouncer.SetMutationPublisher(func() {
		server.ProxyManager.InvalidateOverviewCache()
		websocketHandler.PublishMutation()
	})
	websocketHandler.DataStore = server.DataStore
	websocketHandler.DockerClientFactory = server.DockerClientFactory
	websocketHandler.SignatureService = server.SignatureService
	websocketHandler.ReverseTunnelService = server.ReverseTunnelService
	websocketHandler.KubernetesClientFactory = server.KubernetesClientFactory
	websocketHandler.ProxyManager = server.ProxyManager

	var webhookHandler = webhooks.NewHandler(requestBouncer)
	webhookHandler.DataStore = server.DataStore
	webhookHandler.DockerClientFactory = server.DockerClientFactory
	webhookHandler.UpdateHistory = server.UpdateHistory
	reserveWebhook, completeWebhook := webhookgateway.PersistentAudit(server.DataStore)
	webhookGateway, err := webhookgateway.FromEnvironment(webhookgateway.LocalDispatch(stackHandler, webhookHandler), reserveWebhook, completeWebhook)
	if err != nil {
		return err
	}

	// The top-level handler combines all feature routers into one http.Handler.
	server.Handler = &handler.Handler{
		WebhookGateway:          webhookGateway,
		RoleHandler:             roleHandler,
		AuthHandler:             authHandler,
		BackupHandler:           backupHandler,
		CustomTemplatesHandler:  customTemplatesHandler,
		DockerHandler:           dockerHandler,
		EdgeGroupsHandler:       edgeGroupsHandler,
		EdgeJobsHandler:         edgeJobsHandler,
		EdgeStacksHandler:       edgeStacksHandler,
		EndpointGroupHandler:    endpointGroupHandler,
		EndpointHandler:         endpointHandler,
		EndpointHelmHandler:     endpointHelmHandler,
		EndpointEdgeHandler:     endpointEdgeHandler,
		EndpointProxyHandler:    endpointProxyHandler,
		GitOperationHandler:     gitOperationHandler,
		FileHandler:             fileHandler,
		LDAPHandler:             ldapHandler,
		HelmTemplatesHandler:    helmTemplatesHandler,
		KubernetesHandler:       kubernetesHandler,
		MOTDHandler:             motdHandler,
		RegistryHandler:         registryHandler,
		ResourceControlHandler:  resourceControlHandler,
		SettingsHandler:         settingsHandler,
		NativeExtensionsHandler: nativeExtensionsHandler,
		SSLHandler:              sslHandler,
		StackHandler:            stackHandler,
		StorybookHandler:        storybookHandler,
		SystemHandler:           systemHandler,
		TagHandler:              tagHandler,
		TeamHandler:             teamHandler,
		TeamMembershipHandler:   teamMembershipHandler,
		TemplatesHandler:        templatesHandler,
		UploadHandler:           uploadHandler,
		UserHandler:             userHandler,
		UserActivityHandler:     userActivityHandler,
		WebSocketHandler:        websocketHandler,
		WebhookHandler:          webhookHandler,
	}

	errorLogger := NewHTTPLogger()

	// Middleware wraps the handler like nested decorators in Java. A request goes
	// through the outermost wrapper first, then reaches the feature router.
	handler := adminMonitor.WithRedirect(offlineGate.WaitingMiddleware(time.Minute, server.Handler))

	handler = middlewares.WithPanicLogger(middlewares.WithSlowRequestsLogger(handler))

	handler, err = csrf.WithProtect(handler, server.TrustedOrigins)
	if err != nil {
		return errors.Wrap(err, "failed to create CSRF middleware")
	}

	// HTTP is optional and runs in a goroutine so setup can continue to HTTPS.
	if server.HTTPEnabled {
		go func() {
			log.Info().Str("bind_address", server.BindAddress).Msg("starting HTTP server")
			httpServer := &http.Server{
				Addr:     server.BindAddress,
				Handler:  handler,
				ErrorLog: errorLogger,
			}

			go shutdown(ctx, httpServer)

			err := httpServer.ListenAndServe()
			if err != nil && err != http.ErrServerClosed {
				log.Error().Err(err).Msg("HTTP server failed to start")
			}
		}()
	}

	log.Info().Str("bind_address", server.BindAddressHTTPS).Msg("starting HTTPS server")
	httpsServer := &http.Server{
		Addr:         server.BindAddressHTTPS,
		Handler:      handler,
		ErrorLog:     errorLogger,
		TLSNextProto: make(map[string]func(*http.Server, *tls.Conn, http.Handler)), // Disable HTTP/2
	}

	httpsServer.TLSConfig = crypto.CreateTLSConfiguration(false)
	httpsServer.TLSConfig.GetCertificate = func(*tls.ClientHelloInfo) (*tls.Certificate, error) {
		return server.SSLService.GetRawCertificate(), nil
	}

	go shutdown(ctx, httpsServer)
	go snapshot.NewBackgroundSnapshotter(server.DataStore, server.ReverseTunnelService)

	// This call blocks until shutdown or an error. The certificate is supplied by
	// TLSConfig.GetCertificate above, so the filename arguments can be empty.
	return httpsServer.ListenAndServeTLS("", "")
}

func shutdown(shutdownCtx context.Context, httpServer *http.Server) {
	// Reading from Done blocks until another part of the program cancels the context.
	<-shutdownCtx.Done()

	// Shutdown starts after shutdownCtx is canceled: preserve values, but allow
	// in-flight requests their own bounded grace period instead of canceling it.
	log.Debug().Msg("shutting down the HTTP server")
	shutdownTimeout, cancel := context.WithTimeout(context.WithoutCancel(shutdownCtx), 30*time.Second)
	defer cancel()

	err := httpServer.Shutdown(shutdownTimeout)
	if err != nil {
		log.Error().
			Err(err).
			Msg("failed to shut down the HTTP server")
	}
}
