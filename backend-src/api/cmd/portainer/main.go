package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"os"
	"os/signal"
	"path"
	"runtime"
	"strings"
	"syscall"
	"time"

	portainer "github.com/portainer/portainer/api"
	"github.com/portainer/portainer/api/apikey"
	"github.com/portainer/portainer/api/chisel"
	"github.com/portainer/portainer/api/cli"
	"github.com/portainer/portainer/api/crypto"
	"github.com/portainer/portainer/api/database"
	"github.com/portainer/portainer/api/database/boltdb"
	"github.com/portainer/portainer/api/database/models"
	"github.com/portainer/portainer/api/dataservices"
	"github.com/portainer/portainer/api/datastore"
	"github.com/portainer/portainer/api/datastore/migrator"
	"github.com/portainer/portainer/api/datastore/postinit"
	"github.com/portainer/portainer/api/docker"
	dockerclient "github.com/portainer/portainer/api/docker/client"
	"github.com/portainer/portainer/api/exec"
	"github.com/portainer/portainer/api/filesystem"
	"github.com/portainer/portainer/api/git"
	"github.com/portainer/portainer/api/gitops/scheduling"
	gitopssecrets "github.com/portainer/portainer/api/gitops/secrets"
	"github.com/portainer/portainer/api/gitops/secretsync"
	"github.com/portainer/portainer/api/ha"
	"github.com/portainer/portainer/api/http"
	"github.com/portainer/portainer/api/http/proxy"
	kubeproxy "github.com/portainer/portainer/api/http/proxy/factory/kubernetes"
	"github.com/portainer/portainer/api/http/security/setuptoken"
	"github.com/portainer/portainer/api/internal/authorization"
	"github.com/portainer/portainer/api/internal/edge/edgestacks"
	"github.com/portainer/portainer/api/internal/endpointutils"
	"github.com/portainer/portainer/api/internal/snapshot"
	"github.com/portainer/portainer/api/internal/ssl"
	"github.com/portainer/portainer/api/internal/upgrade"
	"github.com/portainer/portainer/api/jwt"
	"github.com/portainer/portainer/api/kubernetes"
	kubecli "github.com/portainer/portainer/api/kubernetes/cli"
	"github.com/portainer/portainer/api/ldap"
	"github.com/portainer/portainer/api/logs"
	"github.com/portainer/portainer/api/oauth"
	"github.com/portainer/portainer/api/pendingactions"
	"github.com/portainer/portainer/api/pendingactions/actions"
	"github.com/portainer/portainer/api/pendingactions/handlers"
	"github.com/portainer/portainer/api/platform"
	"github.com/portainer/portainer/api/scheduler"
	"github.com/portainer/portainer/api/stacks/deployhistory"
	"github.com/portainer/portainer/api/stacks/deployments"
	"github.com/portainer/portainer/api/stacks/stackutils"
	"github.com/portainer/portainer/api/stacks/updatehistory"
	"github.com/portainer/portainer/pkg/build"
	"github.com/portainer/portainer/pkg/featureflags"
	"github.com/portainer/portainer/pkg/fips"
	"github.com/portainer/portainer/pkg/libhelm"
	libhelmcache "github.com/portainer/portainer/pkg/libhelm/cache"
	"github.com/portainer/portainer/pkg/libhttp/ssrf"
	"github.com/portainer/portainer/pkg/libstack/compose"
	libswarm "github.com/portainer/portainer/pkg/libstack/swarm"
	"github.com/portainer/portainer/pkg/validate"

	"github.com/google/uuid"
	"github.com/rs/zerolog/log"
)

const swarmStackStatusCheckInterval = time.Minute

// initCLI reads and validates the command-line options. It is similar to turning
// Java command-line arguments into a typed configuration object.
func initCLI() *portainer.CLIFlags {
	cliService := cli.Service{}

	flags, err := cliService.ParseFlags(displayVersion(build.ReleaseVersion, portainer.APIVersion))
	if err != nil {
		log.Fatal().Err(err).Msg("failed parsing flags")
	}

	if err := cliService.ValidateFlags(flags); err != nil {
		log.Fatal().Err(err).Msg("failed validating flags")
	}

	return flags
}

func displayVersion(releaseVersion, schemaVersion string) string {
	if releaseVersion != "" {
		return releaseVersion
	}

	return schemaVersion
}

func initFileService(dataStorePath string) portainer.FileService {
	fileService, err := filesystem.NewService(dataStorePath, "")
	if err != nil {
		log.Fatal().Err(err).Msg("failed creating file service")
	}

	return fileService
}

// initDataStore opens the database, creates a new schema when needed, and runs
// migrations for an existing database.
func initDataStore(flags *portainer.CLIFlags, secretKey []byte, fileService portainer.FileService, shutdownCtx context.Context) dataservices.DataStore {
	connection, err := database.NewDatabase("boltdb", *flags.Data, secretKey, *flags.CompactDB)
	if err != nil {
		log.Fatal().Err(err).Msg("failed creating database connection")
	}

	if bconn, ok := connection.(*boltdb.DbConnection); ok {
		bconn.MaxBatchSize = *flags.MaxBatchSize
		bconn.MaxBatchDelay = *flags.MaxBatchDelay
		bconn.InitialMmapSize = *flags.InitialMmapSize
	} else {
		log.Fatal().Msg("failed creating database connection: expecting a boltdb database type but a different one was received")
	}

	store := datastore.NewStore(flags, fileService, connection)

	isNew, err := store.Open()
	if err != nil {
		log.Fatal().Err(err).Msg("failed opening store")
	}

	if *flags.Rollback {
		if err := store.Rollback(false); err != nil {
			log.Fatal().Err(err).Msg("failed rolling back")
		}

		log.Info().Msg("exiting rollback")
		os.Exit(0)
	}

	// Init sets some defaults - it's basically a migration
	if err := store.Init(); err != nil {
		log.Fatal().Err(err).Msg("failed initializing data store")
	}

	if isNew {
		instanceId, err := uuid.NewRandom()
		if err != nil {
			log.Fatal().Err(err).Msg("failed generating instance id")
		}

		migratorInstance := migrator.NewMigrator(&migrator.MigratorParameters{Flags: flags})
		migratorCount := migratorInstance.GetMigratorCountOfCurrentAPIVersion()

		// from MigrateData
		v := models.Version{
			SchemaVersion: portainer.APIVersion,
			Edition:       int(portainer.PortainerCE),
			InstanceID:    instanceId.String(),
			MigratorCount: migratorCount,
		}

		if err := store.VersionService.UpdateVersion(&v); err != nil {
			log.Fatal().Err(err).Msg("failed to update version")
		}

		if err := updateSettingsFromFlags(store, flags); err != nil {
			log.Fatal().Err(err).Msg("failed updating settings from flags")
		}
	} else if err := store.MigrateData(); err != nil {
		log.Fatal().Err(err).Msg("failed migration")
	}

	if err := updateSettingsFromFlags(store, flags); err != nil {
		log.Fatal().Err(err).Msg("failed updating settings from flags")
	}

	// this is for the db restore functionality - needs more tests.
	go func() {
		<-shutdownCtx.Done()

		defer logs.CloseAndLogErr(connection)
	}()

	return store
}

// checkDBSchemaServerVersionMatch checks if the server version matches the db scehma version
func checkDBSchemaServerVersionMatch(dbStore dataservices.DataStore, serverVersion string, serverEdition int) bool {
	v, err := dbStore.Version().Version()
	if err != nil {
		return false
	}

	return v.SchemaVersion == serverVersion && v.Edition == serverEdition
}

func initKubernetesDeployer(kubernetesTokenCacheManager *kubeproxy.TokenCacheManager, kubernetesClientFactory *kubecli.ClientFactory, dataStore dataservices.DataStore, reverseTunnelService portainer.ReverseTunnelService, signatureService portainer.DigitalSignatureService, proxyManager *proxy.Manager) portainer.KubernetesDeployer {
	return exec.NewKubernetesDeployer(kubernetesTokenCacheManager, kubernetesClientFactory, dataStore, reverseTunnelService, signatureService, proxyManager)
}

func initAPIKeyService(datastore dataservices.DataStore) apikey.APIKeyService {
	return apikey.NewAPIKeyService(datastore.APIKeyRepository(), datastore.User())
}

func initJWTService(userSessionTimeout string, dataStore dataservices.DataStore) (portainer.JWTService, error) {
	if userSessionTimeout == "" {
		userSessionTimeout = portainer.DefaultUserSessionTimeout
	}

	return jwt.NewService(userSessionTimeout, dataStore)
}

func initDigitalSignatureService() portainer.DigitalSignatureService {
	return crypto.NewECDSAService(os.Getenv("AGENT_SECRET"))
}

func initSSLService(addr, certPath, keyPath string, fileService portainer.FileService, dataStore dataservices.DataStore, shutdownTrigger context.CancelFunc) (*ssl.Service, error) {
	slices := strings.Split(addr, ":")

	host := slices[0]
	if host == "" {
		host = "0.0.0.0"
	}

	sslService := ssl.NewService(fileService, dataStore, shutdownTrigger)

	if err := sslService.Init(host, certPath, keyPath); err != nil {
		return nil, err
	}

	return sslService, nil
}

func initSnapshotService(
	snapshotIntervalFromFlag string,
	dataStore dataservices.DataStore,
	dockerClientFactory *dockerclient.ClientFactory,
	kubernetesClientFactory *kubecli.ClientFactory,
	pendingActionsService *pendingactions.PendingActionsService,
) (portainer.SnapshotService, error) {
	dockerSnapshotter := docker.NewSnapshotter(dockerClientFactory)
	kubernetesSnapshotter := kubernetes.NewSnapshotter(kubernetesClientFactory)

	snapshotService, err := snapshot.NewService(snapshotIntervalFromFlag, dataStore, dockerSnapshotter, kubernetesSnapshotter, pendingActionsService)
	if err != nil {
		return nil, err
	}

	return snapshotService, nil
}

func resolveSetupToken(tx dataservices.DataStoreTx, providedToken string) (string, error) {
	admins, err := tx.User().UsersByRole(portainer.AdministratorRole)
	if err != nil {
		return "", err
	}
	if len(admins) > 0 {
		return "", nil
	}

	if providedToken != "" {
		log.Info().Msg("using custom setup token; admin initialization and backup restore require this token in the X-Setup-Token header")
		return providedToken, nil
	}

	token, err := setuptoken.Generate()
	if err != nil {
		return "", err
	}

	setuptoken.LogToken(token)

	return token, nil
}

func initStatus(instanceID string) *portainer.Status {
	return &portainer.Status{
		Version:    portainer.APIVersion,
		InstanceID: instanceID,
	}
}

func updateSettingsFromFlags(dataStore dataservices.DataStore, flags *portainer.CLIFlags) error {
	settings, err := dataStore.Settings().Settings()
	if err != nil {
		return err
	}

	settings.SnapshotInterval = cmp.Or(*flags.SnapshotInterval, settings.SnapshotInterval)
	settings.LogoURL = cmp.Or(*flags.Logo, settings.LogoURL)
	settings.EnableEdgeComputeFeatures = cmp.Or(*flags.EnableEdgeComputeFeatures, settings.EnableEdgeComputeFeatures)
	settings.EdgePortainerURL = cmp.Or(*flags.EdgePortainerURL, settings.EdgePortainerURL)
	settings.TrustOnFirstConnect = cmp.Or(*flags.EdgeTrustOnFirstConnect, settings.TrustOnFirstConnect)
	settings.TemplatesURL = cmp.Or(*flags.Templates, settings.TemplatesURL)

	if flags.KubectlShellImageSet {
		settings.KubectlShellImage = *flags.KubectlShellImage
	}

	if *flags.Labels != nil {
		settings.BlackListedLabels = *flags.Labels
	}

	settings.AgentSecret = ""
	if agentKey, ok := os.LookupEnv("AGENT_SECRET"); ok {
		settings.AgentSecret = agentKey
	}

	if err := dataStore.Settings().UpdateSettings(settings); err != nil {
		return err
	}

	sslSettings, err := dataStore.SSLSettings().Settings()
	if err != nil {
		return err
	}

	if *flags.HTTPDisabled {
		sslSettings.HTTPEnabled = false
	} else if *flags.HTTPEnabled {
		sslSettings.HTTPEnabled = true
	}

	return dataStore.SSLSettings().UpdateSettings(sslSettings)
}

func loadAndParseKeyPair(fileService portainer.FileService, signatureService portainer.DigitalSignatureService) error {
	private, public, err := fileService.LoadKeyPair()
	if err != nil {
		return err
	}

	return signatureService.ParseKeyPair(private, public)
}

func generateAndStoreKeyPair(fileService portainer.FileService, signatureService portainer.DigitalSignatureService) error {
	private, public, err := signatureService.GenerateKeyPair()
	if err != nil {
		return err
	}

	privateHeader, publicHeader := signatureService.PEMHeaders()

	return fileService.StoreKeyPair(private, public, privateHeader, publicHeader)
}

func initKeyPair(fileService portainer.FileService, signatureService portainer.DigitalSignatureService) error {
	existingKeyPair, err := fileService.KeyPairFilesExist()
	if err != nil {
		log.Fatal().Err(err).Msg("failed checking for existing key pair")
	}

	if existingKeyPair {
		return loadAndParseKeyPair(fileService, signatureService)
	}

	return generateAndStoreKeyPair(fileService, signatureService)
}

// dbSecretPath build the path to the file that contains the db encryption
// secret. Normally in Docker this is built from the static path inside
// portainer.DefaultSecretsDir for example: /run/secrets/<keyFilenameFlag> but
// for ease of use outside Docker it also accepts an absolute path
func dbSecretPath(keyFilenameFlag string) string {
	if path.IsAbs(keyFilenameFlag) {
		return keyFilenameFlag
	}
	return filesystem.JoinPaths(portainer.DefaultSecretsDir, keyFilenameFlag)
}

func loadEncryptionSecretKey(keyfilename string) []byte {
	content, err := os.ReadFile(keyfilename)
	if err != nil {
		if os.IsNotExist(err) {
			log.Info().Str("filename", keyfilename).Msg("encryption key file not present")
		} else {
			log.Info().Err(err).Msg("error reading encryption key file")
		}

		return nil
	}

	// return a 32 byte hash of the secret (required for AES)
	// fips compliant version of this is not implemented in -ce
	hash := sha256.Sum256(content)

	return hash[:]
}

// buildServer is the application's "composition root": it creates the services
// and connects their dependencies before returning the HTTP server. In a Java
// application, a dependency-injection framework often performs this job.
func buildServer(flags *portainer.CLIFlags, shutdownCtx context.Context, shutdownTrigger context.CancelFunc) portainer.Server {
	if flags.FeatureFlags != nil {
		featureflags.Parse(*flags.FeatureFlags, portainer.SupportedFeatureFlags)
	}

	trustedOrigins := []string{}
	if *flags.TrustedOrigins != "" {
		// validate if the trusted origins are valid urls
		for origin := range strings.SplitSeq(*flags.TrustedOrigins, ",") {
			if !validate.IsTrustedOrigin(origin) {
				log.Fatal().Str("trusted_origin", origin).Msg("invalid trusted origin: must be scheme://host or scheme://host:port (e.g. https://example.com)")
			}

			trustedOrigins = append(trustedOrigins, origin)
		}
	}

	// -ce can not ever be run in FIPS mode
	fips.InitFIPS(false)

	fileService := initFileService(*flags.Data)
	encryptionKey := loadEncryptionSecretKey(dbSecretPath(*flags.SecretKeyName))
	if encryptionKey == nil {
		log.Info().Msg("proceeding without encryption key")
	}

	dataStore := initDataStore(flags, encryptionKey, fileService, shutdownCtx)

	if err := dataStore.CheckCurrentEdition(); err != nil {
		log.Fatal().Err(err).Msg("")
	}

	// check if the db schema version matches with server version
	if !checkDBSchemaServerVersionMatch(dataStore, portainer.APIVersion, int(portainer.Edition)) {
		log.Fatal().Msg("The database schema version does not align with the server version. Please consider reverting to the previous server version or addressing the database migration issue.")
	}

	removeLeftoverStackEnvFiles(dataStore, *flags.Data)

	if err := ssrf.Configure(dataStore.AllowList()); err != nil {
		log.Fatal().Err(err).Msg("failed initializing ssrf service")
	}

	if !ssrf.WrapDefaultTransport() {
		log.Fatal().Msg("failed to wrap default HTTP transport with SSRF protection")
	}

	git.InstallSSRFProtocols()

	instanceID, err := dataStore.Version().InstanceID()
	if err != nil {
		log.Fatal().Err(err).Msg("failed getting instance id")
	}

	apiKeyService := initAPIKeyService(dataStore)

	settings, err := dataStore.Settings().Settings()
	if err != nil {
		log.Fatal().Err(err).Msg("")
	}

	jwtService, err := initJWTService(settings.UserSessionTimeout, dataStore)
	if err != nil {
		log.Fatal().Err(err).Msg("failed initializing JWT service")
	}

	ldapService := ldap.Service{}

	oauthService := oauth.NewService()

	gitService := git.NewService(shutdownCtx)

	cryptoService := crypto.Service{}

	signatureService := initDigitalSignatureService()

	edgeStacksService := edgestacks.NewService(dataStore, fileService)

	sslService, err := initSSLService(*flags.AddrHTTPS, *flags.TLSCert, *flags.TLSKey, fileService, dataStore, shutdownTrigger)
	if err != nil {
		log.Fatal().Err(err).Msg("")
	}

	sslSettings, err := sslService.GetSSLSettings()
	if err != nil {
		log.Fatal().Err(err).Msg("failed to get SSL settings")
	}

	if err := initKeyPair(fileService, signatureService); err != nil {
		log.Fatal().Err(err).Msg("failed initializing key pair")
	}

	reverseTunnelService := chisel.NewService(dataStore, shutdownCtx, fileService)

	if err := libhelmcache.Initialize(settings.UserSessionTimeout); err != nil {
		log.Fatal().Err(err).Msg("failed initializing Helm registry cache")
	}

	dockerClientFactory := dockerclient.NewClientFactory(signatureService, reverseTunnelService)

	kubernetesClientFactory, err := kubecli.NewClientFactory(signatureService, reverseTunnelService, dataStore, instanceID, *flags.AddrHTTPS, settings.UserSessionTimeout)
	if err != nil {
		log.Fatal().Err(err).Msg("failed initializing Kubernetes Client Factory service")
	}

	authorizationService := authorization.NewService(dataStore)
	authorizationService.K8sClientFactory = kubernetesClientFactory

	kubernetesTokenCacheManager := kubeproxy.NewTokenCacheManager()

	kubeClusterAccessService := kubernetes.NewKubeClusterAccessService(*flags.BaseURL, *flags.AddrHTTPS, sslSettings.CertPath)

	proxyManager := proxy.NewManager(kubernetesClientFactory)
	proxyManager.Start(shutdownCtx)

	reverseTunnelService.ProxyManager = proxyManager

	composeDeployer := compose.NewComposeDeployer()

	composeStackManager := exec.NewComposeStackManager(composeDeployer, proxyManager)

	swarmStackManager := exec.NewSwarmStackManager(libswarm.NewSwarmDeployer(), proxyManager)

	kubernetesDeployer := initKubernetesDeployer(kubernetesTokenCacheManager, kubernetesClientFactory, dataStore, reverseTunnelService, signatureService, proxyManager)

	pendingActionsService := pendingactions.NewService(dataStore, kubernetesClientFactory)
	pendingActionsService.RegisterHandler(actions.CleanNAPWithOverridePolicies, handlers.NewHandlerCleanNAPWithOverridePolicies(authorizationService, dataStore))
	pendingActionsService.RegisterHandler(actions.CleanupNamespaceRecords, handlers.NewHandlerCleanupNamespaceRecords(dataStore, kubernetesClientFactory))
	pendingActionsService.RegisterHandler(actions.DeletePortainerK8sRegistrySecrets, handlers.NewHandlerDeleteRegistrySecrets(authorizationService, dataStore, kubernetesClientFactory))
	pendingActionsService.RegisterHandler(actions.SyncPortainerK8sRegistrySecrets, handlers.NewHandlerSyncK8sRegistrySecrets(dataStore, kubernetesClientFactory))
	pendingActionsService.RegisterHandler(actions.PostInitMigrateEnvironment, handlers.NewHandlerPostInitMigrateEnvironment(authorizationService, dataStore, kubernetesClientFactory, dockerClientFactory, *flags.Assets, kubernetesDeployer))

	snapshotService, err := initSnapshotService(*flags.SnapshotInterval, dataStore, dockerClientFactory, kubernetesClientFactory, pendingActionsService)
	if err != nil {
		log.Fatal().Err(err).Msg("failed initializing snapshot service")
	}

	snapshotService.Start(shutdownCtx)

	proxyManager.NewProxyFactory(dataStore, signatureService, reverseTunnelService, dockerClientFactory, kubernetesClientFactory, kubernetesTokenCacheManager, gitService, snapshotService, jwtService)

	helmPackageManager := libhelm.NewHelmPackageManager()

	applicationStatus := initStatus(instanceID)

	// channel to control when the admin user is created
	adminCreationDone := make(chan struct{}, 1)

	go endpointutils.InitEndpoint(shutdownCtx, adminCreationDone, flags, dataStore, snapshotService)

	adminPasswordHash := ""

	if *flags.AdminPasswordFile != "" {
		content, err := fileService.GetFileContent(*flags.AdminPasswordFile, "")
		if err != nil {
			log.Fatal().Err(err).Msg("failed getting admin password file")
		}

		adminPasswordHash, err = cryptoService.Hash(strings.TrimSuffix(string(content), "\n"))
		if err != nil {
			log.Fatal().Err(err).Msg("failed hashing admin password")
		}
	} else if *flags.AdminPassword != "" {
		adminPasswordHash = *flags.AdminPassword
	}

	if adminPasswordHash != "" {
		users, err := dataStore.User().UsersByRole(portainer.AdministratorRole)
		if err != nil {
			log.Fatal().Err(err).Msg("failed getting admin user")
		}

		if len(users) == 0 {
			log.Info().Msg("created admin user with the given password.")

			user := &portainer.User{
				Username: "admin",
				Role:     portainer.AdministratorRole,
				Password: adminPasswordHash,
			}

			if err := dataStore.User().Create(user); err != nil {
				log.Fatal().Err(err).Msg("failed creating admin user")
			}

			// notify the admin user is created, the endpoint initialization can start
			adminCreationDone <- struct{}{}
		} else {
			log.Info().Msg("instance already has an administrator user defined, skipping admin password related flags.")
		}
	}

	setupToken := ""
	if adminPasswordHash == "" && !*flags.NoSetupToken {
		if err := dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
			var txErr error
			setupToken, txErr = resolveSetupToken(tx, *flags.SetupToken)
			return txErr
		}); err != nil {
			log.Fatal().Err(err).Msg("failed initializing setup token")
		}
	}

	if err := reverseTunnelService.StartTunnelServer(*flags.TunnelAddr, *flags.TunnelPort, snapshotService); err != nil {
		log.Fatal().Err(err).Msg("failed starting tunnel server")
	}

	sched := scheduler.NewScheduler(shutdownCtx)
	vaultTokenRenewer := gitopssecrets.NewVaultTokenRenewer(dataStore)
	vaultTokenRenewer.Start(shutdownCtx)
	stackDeployer := deployments.NewStackDeployer(swarmStackManager, composeStackManager, kubernetesDeployer, dockerClientFactory, dataStore)
	secretSync := secretsync.NewReconciler(dataStore, secretSyncInterval(flags))
	stackDeployer.SetSecretSyncRecorder(secretSync)
	secretSync.Start(shutdownCtx)
	// One recorder for all deployments, so overlapping updates of a stack see each other
	updateHistory := updatehistory.NewRecorder(dataStore, updatehistory.NewDockerInspector(dockerClientFactory))
	deployHistory := deployhistory.NewRecorder(dataStore)
	// Deployments the previous process left pending have no known result
	if err := dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return deployhistory.FinalizeInterruptedTx(tx, time.Now())
	}); err != nil {
		log.Warn().Err(err).Msg("unable to finalize interrupted stack deployments")
	}
	// Updates the previous process left pending have no known result; settle
	// them before GitOps polling can start new ones
	if err := dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return updatehistory.FinalizeInterruptedTx(tx, time.Now())
	}); err != nil {
		log.Warn().Err(err).Msg("unable to finalize interrupted image updates")
	}
	sourceScheduler := scheduling.NewSourceScheduler(sched, dataStore, scheduling.Deployers{
		Stack: func(ctx context.Context, stackID portainer.StackID) error {
			ctx = deployhistory.WithRecorder(updatehistory.WithRecorder(ctx, updateHistory), deployHistory)
			return deployments.RedeployWhenChanged(ctx, stackID, stackDeployer, dataStore, gitService, fileService)
		},
		StackExists: dataStore.Stack().Exists,
		EdgeStackExists: func(edgeStackID portainer.EdgeStackID) (bool, error) {
			_, err := dataStore.EdgeStack().EdgeStack(edgeStackID)
			if dataservices.IsErrObjectNotFound(err) {
				return false, nil
			}

			return err == nil, err
		},
	})
	sourceScheduler.SourceChanged = func(sourceID portainer.SourceID) {
		vaultTokenRenewer.NotifySourceChanged(sourceID)
		secretSync.NotifySourceChanged(sourceID)
	}
	if err := sourceScheduler.ReconcileAll(); err != nil {
		log.Fatal().Err(err).Msg("failed to start source scheduler")
	}

	sched.StartJobEvery(swarmStackStatusCheckInterval, func() error {
		return deployments.ReconcileSwarmStackStatus(shutdownCtx, dataStore, swarmStackManager)
	})

	sslDBSettings, err := dataStore.SSLSettings().Settings()
	if err != nil {
		log.Fatal().Msg("failed to fetch SSL settings from DB")
	}

	platformService := platform.NewService(dataStore)

	upgradeService, err := upgrade.NewService(
		*flags.Assets,
		kubernetesClientFactory,
		dockerClientFactory,
		composeStackManager,
		dataStore,
		fileService,
		stackDeployer,
	)
	if err != nil {
		log.Fatal().Err(err).Msg("failed initializing upgrade service")
	}

	// Our normal migrations run as part of the database initialization
	// but some more complex migrations require access to a kubernetes or docker
	// client. Therefore we run a separate migration process just before
	// starting the server.
	postInitMigrator := postinit.NewPostInitMigrator(
		kubernetesClientFactory,
		dockerClientFactory,
		dataStore,
		*flags.Assets,
		kubernetesDeployer,
	)
	if err := postInitMigrator.PostInitMigrate(); err != nil {
		log.Fatal().Err(err).Msg("failure during post init migrations")
	}

	if err := dataStore.UpdateTx(func(tx dataservices.DataStoreTx) error {
		return recoverStaleDeployingStacks(tx)
	}); err != nil {
		log.Info().Err(err).
			Msg("Error recovering stale deploying stacks")
	}

	return &http.Server{
		AuthorizationService:        authorizationService,
		ReverseTunnelService:        reverseTunnelService,
		Status:                      applicationStatus,
		BindAddress:                 *flags.Addr,
		BindAddressHTTPS:            *flags.AddrHTTPS,
		CSP:                         *flags.CSP,
		HTTPEnabled:                 sslDBSettings.HTTPEnabled,
		AssetsPath:                  *flags.Assets,
		DataStore:                   dataStore,
		EdgeStacksService:           edgeStacksService,
		SwarmStackManager:           swarmStackManager,
		ComposeStackManager:         composeStackManager,
		KubernetesDeployer:          kubernetesDeployer,
		HelmPackageManager:          helmPackageManager,
		APIKeyService:               apiKeyService,
		CryptoService:               cryptoService,
		JWTService:                  jwtService,
		FileService:                 fileService,
		LDAPService:                 ldapService,
		OAuthService:                oauthService,
		GitService:                  gitService,
		ProxyManager:                proxyManager,
		KubernetesTokenCacheManager: kubernetesTokenCacheManager,
		KubeClusterAccessService:    kubeClusterAccessService,
		SignatureService:            signatureService,
		SnapshotService:             snapshotService,
		SSLService:                  sslService,
		DockerClientFactory:         dockerClientFactory,
		KubernetesClientFactory:     kubernetesClientFactory,
		SourceScheduler:             sourceScheduler,
		ShutdownTrigger:             shutdownTrigger,
		StackDeployer:               stackDeployer,
		UpdateHistory:               updateHistory,
		DeployHistory:               deployHistory,
		SecretSync:                  secretSync,
		ExtensionHubURL:             *flags.ExtensionHubURL,
		UpgradeService:              upgradeService,
		AdminCreationDone:           adminCreationDone,
		PendingActionsService:       pendingActionsService,
		PlatformService:             platformService,
		PullLimitCheckDisabled:      *flags.PullLimitCheckDisabled,
		TrustedOrigins:              trustedOrigins,
		SetupToken:                  setupToken,
	}
}

func main() {
	// Go starts this function automatically because this file belongs to package main.
	logs.ConfigureLogger()
	logs.SetLoggingMode("PRETTY")

	flags := initCLI()

	logs.SetLoggingLevel(*flags.LogLevel)
	logs.SetLoggingMode(*flags.LogMode)

	if err := prepareDataDir(*flags.Data); err != nil {
		log.Fatal().Err(err).Msg("unable to use the data directory")
	}

	// HA is optional. Gate the whole process before filesystem/datastore setup;
	// BoltDB's own lock is too late for encryption migration and file backups.
	if mode := os.Getenv("VESSEL_HA_MODE"); mode != "" && mode != "disabled" {
		waiting, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		log.Info().Msg("waiting for exclusive HA storage ownership")
		lease, err := ha.Acquire(waiting, *flags.Data, mode)
		canceled := waiting.Err() != nil
		stop()
		if err != nil {
			if canceled {
				return
			}
			log.Fatal().Err(err).Msg("unable to acquire HA storage ownership")
		}
		// Do not unlock during shutdown: background work and datastore teardown
		// must finish before the OS releases this process's file descriptors.
		defer runtime.KeepAlive(lease)
		log.Info().Msg("acquired exclusive HA storage ownership")
	}

	// The loop lets Portainer rebuild and restart its server after an internal
	// shutdown request, such as restoring a database backup.
	for {
		// A context is Go's standard way to tell related work to stop. Calling
		// shutdownTrigger cancels shutdownCtx and begins graceful shutdown.
		shutdownCtx, shutdownTrigger := context.WithCancel(context.Background())
		server := buildServer(flags, shutdownCtx, shutdownTrigger)

		log.Info().
			Str("version", displayVersion(build.ReleaseVersion, portainer.APIVersion)).
			Str("database_version", portainer.APIVersion).
			Str("build_number", build.BuildNumber).
			Str("image_tag", build.ImageTag).
			Str("nodejs_version", build.NodejsVersion).
			Str("bun_version", build.BunVersion).
			Str("webpack_version", build.WebpackVersion).
			Str("go_version", build.GoVersion).
			Msg("starting Vessel HQ")

		// Start blocks while the HTTPS server is running, much like ServerSocket.accept
		// keeps a Java server alive. It returns when the server stops or fails.
		err := server.Start(shutdownCtx)

		log.Info().Err(err).Msg("HTTP server exited")
	}
}

// removeLeftoverStackEnvFiles removes the stack.env files earlier versions left in the project
// folders, with resolved Vault values. It runs before any deployment can start.
func removeLeftoverStackEnvFiles(dataStore dataservices.DataStore, dataPath string) {
	var stacks []portainer.Stack
	if err := dataStore.ViewTx(func(tx dataservices.DataStoreTx) error {
		var err error
		stacks, err = tx.Stack().ReadAll()
		return err
	}); err != nil {
		log.Warn().Err(err).Msg("unable to read stacks to remove leftover stack env files")
		return
	}

	if err := stackutils.RemoveGeneratedEnvFiles(stacks, dataPath, false); err != nil {
		log.Warn().Err(err).Msg("unable to remove leftover stack env files")
	}
}

// recoverStaleDeployingStacks resets any stack that was left in the Deploying state
// (e.g. because the server was restarted mid-deployment) to the Error state so the
// user can retry.
func recoverStaleDeployingStacks(tx dataservices.DataStoreTx) error {
	stacks, err := tx.Stack().ReadAll(func(s portainer.Stack) bool {
		return s.Status == portainer.StackStatusDeploying
	})
	if err != nil {
		return err
	}

	for _, stack := range stacks {
		stack.Status = portainer.StackStatusError
		stack.DeploymentStatus = append(stack.DeploymentStatus, portainer.StackDeploymentStatus{
			Status:  portainer.StackStatusError,
			Time:    time.Now().Unix(),
			Message: "Deployment interrupted by server restart",
		})

		if err := tx.Stack().Update(stack.ID, &stack); err != nil {
			log.Warn().Err(err).
				Int("stack_id", int(stack.ID)).
				Str("context", "RecoverStaleDeployingStacks").
				Msg("Unable to recover stale deploying stack")
			continue
		}
		log.Debug().
			Int("stack_id", int(stack.ID)).
			Str("stack_name", stack.Name).
			Str("context", "RecoverStaleDeployingStacks").
			Msg("Recovered stale deploying stack to error state")
	}

	return nil
}

// secretSyncInterval is the interval between two Vault checks of a stack's secret mappings.
// The flag was validated at startup.
func secretSyncInterval(flags *portainer.CLIFlags) time.Duration {
	if flags.SecretSyncInterval != nil {
		if d, err := time.ParseDuration(*flags.SecretSyncInterval); err == nil && d >= cli.MinSecretSyncInterval {
			return d
		}
	}

	d, _ := time.ParseDuration(portainer.DefaultSecretSyncInterval)

	return d
}
