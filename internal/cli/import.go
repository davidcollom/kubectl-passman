package cli

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/chrisns/kubectl-passman/internal/registry"
	"github.com/chrisns/kubectl-passman/pkg/passman"
	"github.com/chrisns/kubectl-passman/pkg/provider"
	"github.com/urfave/cli"
	"k8s.io/client-go/tools/clientcmd"
	"k8s.io/client-go/tools/clientcmd/api"
)

// KubeConfig creates a local alias for Kubeconfig.
type KubeConfig = api.Config

// UserInfo creates a local alias for UserInfo.
type UserInfo = api.AuthInfo

var (
	// ErrCredentialAlreadyExists indicates a credential already exists in the provider.
	ErrCredentialAlreadyExists = errors.New("credential already exists")
	// ErrNoCredentialsFound indicates no credentials were found for a user.
	ErrNoCredentialsFound = errors.New("no credentials found for user")
	// ErrUserNotFound indicates the specified user was not found.
	ErrUserNotFound = errors.New("user not found")
	// ErrCredentialValidation indicates credential validation failed.
	ErrCredentialValidation = errors.New("credential validation failed")
)

// ImportCommand creates the import command for migrating kubeconfig credentials.
func ImportCommand() cli.Command {
	return cli.Command{
		Name:  "import",
		Usage: "Import kubeconfig credentials into a password manager",
		Description: `This command will:
1. Backup your existing kubeconfig file
2. Extract credentials from users with direct auth (token, certificates)
3. Store them in the specified password manager
4. Generate a new kubeconfig with exec plugin configurations
5. Replace your kubeconfig with the new version

The original kubeconfig will be backed up in a private, uniquely named temporary file.`,
		Flags: []cli.Flag{
			cli.StringFlag{
				Name:  "kubeconfig, k",
				Value: getDefaultKubeconfigPath(),
				Usage: "Path to kubeconfig file",
			},
			cli.StringFlag{
				Name:  "provider, p",
				Usage: "Password manager provider to use (required)",
			},
			cli.StringFlag{
				Name:  "prefix",
				Value: applicationName,
				Usage: "Prefix for stored credential names",
			},
			cli.BoolFlag{
				Name:  "dry-run",
				Usage: "Show what would be done without making changes",
			},
			cli.BoolFlag{
				Name:  "force",
				Usage: "Overwrite existing credentials in the password manager",
			},
		},
		Action: handleImportCommand,
	}
}

// handleImportCommand handles the import command execution.
func handleImportCommand(ctx *cli.Context) error {
	config, err := parseImportConfig(ctx)
	if err != nil {
		return err
	}

	prov, err := validateProvider(config.providerName)
	if err != nil {
		return err
	}

	printImportHeader(config)

	kubeconfig, usersToMigrate, err := prepareImport(config.kubeconfigPath)
	if err != nil {
		return err
	}

	if len(usersToMigrate) == 0 {
		fmt.Println("No users with direct credentials found to migrate")

		return nil
	}

	printUsersToMigrate(usersToMigrate)

	fmt.Println("\n=== Starting Import Process ===")

	if err := handleBackup(config); err != nil {
		return err
	}

	fmt.Printf("\n=== Starting Migration of %d user(s) ===\n", len(usersToMigrate))

	if err := processUserMigrations(kubeconfig, usersToMigrate, config, prov); err != nil {
		return err
	}

	fmt.Println("\n=== Finalising Import ===")

	if err := finalizeImport(config, kubeconfig); err != nil {
		return err
	}

	fmt.Println("\n✅ Import completed successfully!")

	return nil
}

// importConfig holds all configuration for the import operation.
type importConfig struct {
	providerName   string
	kubeconfigPath string
	prefix         string
	dryRun         bool
	force          bool
}

// parseImportConfig extracts and validates command line arguments.
func parseImportConfig(ctx *cli.Context) (*importConfig, error) {
	providerName := ctx.String("provider")
	if providerName == "" {
		return nil, cli.NewExitError("Provider is required. Use --provider flag", 1)
	}

	return &importConfig{
		providerName:   providerName,
		kubeconfigPath: ctx.String("kubeconfig"),
		prefix:         ctx.String("prefix"),
		dryRun:         ctx.Bool("dry-run"),
		force:          ctx.Bool("force"),
	}, nil
}

// validateProvider checks if the specified provider exists.
func validateProvider(providerName string) (provider.Provider, error) {
	prov, exists := registry.GetProvider(providerName)
	if !exists {
		availableProviders := getAvailableProviders()

		return nil, cli.NewExitError(
			fmt.Sprintf("Provider '%s' not found. Available providers: %s",
				providerName, strings.Join(availableProviders, ", ")), 1)
	}

	return prov, nil
}

// printImportHeader displays the import configuration to the user.
func printImportHeader(config *importConfig) {
	fmt.Printf("Importing kubeconfig credentials from: %s\n", config.kubeconfigPath)
	fmt.Printf("Using provider: %s\n", config.providerName)
	fmt.Printf("Credential prefix: %s\n", config.prefix)

	if config.dryRun {
		fmt.Println("DRY RUN - No changes will be made")
	}
}

// prepareImport loads kubeconfig and identifies users to migrate.
func prepareImport(kubeconfigPath string) (kubeconfig *KubeConfig, users []string, err error) {
	kubeconfig, err = clientcmd.LoadFromFile(kubeconfigPath)
	if err != nil {
		return nil, nil, cli.NewExitError(fmt.Sprintf("Failed to load kubeconfig: %v", err), 1)
	}

	users = findUsersWithCredentials(kubeconfig)

	return kubeconfig, users, nil
}

// printUsersToMigrate displays the list of users that will be migrated.
func printUsersToMigrate(usersToMigrate []string) {
	fmt.Printf("Found %d user(s) with credentials to migrate:\n", len(usersToMigrate))

	for _, userName := range usersToMigrate {
		fmt.Printf("  - %s\n", userName)
	}
}

// handleBackup creates a backup of the original kubeconfig if not in dry-run mode.
func handleBackup(config *importConfig) error {
	if config.dryRun {
		fmt.Println("⏭️  Skipping backup (dry-run mode)")

		return nil
	}

	fmt.Println("💾 Creating backup of original kubeconfig...")

	backupPath, err := backupKubeconfig(config.kubeconfigPath)
	if err != nil {
		return cli.NewExitError(fmt.Sprintf("Failed to backup kubeconfig: %v", err), 1)
	}

	fmt.Printf("✅ Backed up original kubeconfig to: %s\n", backupPath)

	return nil
}

// migrationStats tracks the results of user migrations.
type migrationStats struct {
	migrated int
	skipped  int
}

// processUserMigrations handles the migration of all users.
func processUserMigrations(
	kubeconfig *KubeConfig,
	usersToMigrate []string,
	config *importConfig,
	prov provider.Provider,
) error {
	stats := &migrationStats{}

	for i, userName := range usersToMigrate {
		err := processSingleUserMigration(
			kubeconfig,
			userName,
			i+1,
			len(usersToMigrate),
			config,
			prov,
			stats,
		)
		if err != nil {
			return err
		}
	}

	printMigrationSummary(config, stats)

	return nil
}

// processSingleUserMigration handles the migration of a single user.
func processSingleUserMigration(
	kubeconfig *KubeConfig,
	userName string,
	userIndex, totalUsers int,
	config *importConfig,
	prov provider.Provider,
	stats *migrationStats,
) error {
	credentialName := fmt.Sprintf("%s-%s", config.prefix, userName)

	fmt.Printf("🔄 [%d/%d] Migrating user '%s'...\n", userIndex, totalUsers, userName)

	if config.dryRun {
		fmt.Printf("   ⏭️  Would migrate to credential '%s' (dry-run)\n", credentialName)

		return nil
	}

	err := migrateUser(
		kubeconfig,
		userName,
		credentialName,
		prov,
		config.providerName,
		config.force,
	)
	if err != nil {
		return handleMigrationError(err, userName, credentialName, stats)
	}

	fmt.Printf("   ✅ Successfully migrated to credential '%s'\n", credentialName)

	stats.migrated++

	return nil
}

// handleMigrationError processes errors that occur during user migration.
func handleMigrationError(err error, userName, credentialName string, stats *migrationStats) error {
	// Check if it's just a credential already exists error
	if errors.Is(err, ErrCredentialAlreadyExists) {
		fmt.Printf(
			"   ⚠️  Credential '%s' already exists (skipping, use --force to overwrite)\n",
			credentialName,
		)

		stats.skipped++

		return nil
	}

	// Handle validation errors
	if errors.Is(err, ErrCredentialValidation) || errors.Is(err, ErrNoCredentialsFound) {
		fmt.Printf(
			"   ⚠️  Failed to process credentials for '%s': %v (skipping)\n",
			userName,
			err,
		)

		stats.skipped++

		return nil
	}

	return fmt.Errorf("failed to migrate user: %w", err)
}

// printMigrationSummary prints the final migration results.
func printMigrationSummary(config *importConfig, stats *migrationStats) {
	if config.dryRun {
		return
	}

	if stats.skipped > 0 {
		fmt.Printf(
			"✅ Migration completed: %d migrated, %d skipped (errors or already exist)\n",
			stats.migrated,
			stats.skipped,
		)
	} else {
		fmt.Printf("✅ All %d user(s) migrated successfully!\n", stats.migrated)
	}
}

// finalizeImport writes the updated kubeconfig if not in dry-run mode.
func finalizeImport(config *importConfig, kubeconfig *KubeConfig) error {
	if config.dryRun {
		fmt.Println("⏭️  Skipping kubeconfig update (dry-run mode)")

		return nil
	}

	fmt.Println("📝 Writing updated kubeconfig...")

	err := writeKubeconfig(config.kubeconfigPath, kubeconfig)
	if err != nil {
		return cli.NewExitError(fmt.Sprintf("Failed to write new kubeconfig: %v", err), 1)
	}

	fmt.Printf("✅ Successfully updated kubeconfig at: %s\n", config.kubeconfigPath)

	return nil
}

// getDefaultKubeconfigPath returns the default kubeconfig path.
func getDefaultKubeconfigPath() string {
	if kubeconfig := os.Getenv("KUBECONFIG"); kubeconfig != "" {
		return kubeconfig
	}

	homeDir, err := os.UserHomeDir()
	if err != nil {
		return ""
	}

	return filepath.Clean(filepath.Join(homeDir, ".kube", "config"))
}

// findUsersWithCredentials identifies users that have direct credentials.
func findUsersWithCredentials(kubeconfig *KubeConfig) []string {
	var users []string

	for name, user := range kubeconfig.AuthInfos {
		// We ignore existing Exec implementations
		if user.Exec != nil {
			continue
		}

		hasCredentials := user.Token != "" ||
			len(user.ClientCertificateData) != 0 ||
			user.ClientCertificate != "" ||
			len(user.ClientKeyData) != 0 ||
			user.ClientKey != "" ||
			(user.Username != "" && user.Password != "")

		// Skip users that already use exec plugins
		if hasCredentials {
			users = append(users, name)
		}
	}

	return users
}

const KubeConfigFileMode os.FileMode = 0o600 // Default file mode for kubeconfig (Backup) files

// backupKubeconfig creates a backup of the original kubeconfig file.
func backupKubeconfig(originalPath string) (string, error) {
	data, err := os.ReadFile(filepath.Clean(originalPath))
	if err != nil {
		return "", fmt.Errorf("failed to read original kubeconfig: %w", err)
	}

	backup, err := os.CreateTemp("", "kubeconfig-backup-*")
	if err != nil {
		return "", fmt.Errorf("failed to create backup: %w", err)
	}

	backupPath := backup.Name()
	_, writeErr := backup.Write(data)
	closeErr := backup.Close()

	if backupErr := errors.Join(writeErr, closeErr); backupErr != nil {
		cleanupErr := os.Remove(backupPath)

		return "", fmt.Errorf(
			"failed to write or close backup: %w",
			errors.Join(backupErr, cleanupErr),
		)
	}

	return backupPath, nil
}

// migrateUser migrates a single user's credentials to the password manager.
func migrateUser(
	kubeconfig *KubeConfig,
	userName, credentialName string,
	prov provider.Provider,
	providerName string,
	force bool,
) error {
	// Find the user
	var userInfo *UserInfo

	for name, info := range kubeconfig.AuthInfos {
		if name == userName {
			userInfo = info

			break
		}
	}

	if userInfo == nil {
		return fmt.Errorf("%w: %s", ErrUserNotFound, userName)
	}

	// Convert to JSON for storage
	credentialJSON, err := json.Marshal(userInfo)
	if err != nil {
		return fmt.Errorf("failed to marshal credentials: %w", err)
	}

	// Validate the credential format
	validatedCredential, err := passman.FormatValidator(string(credentialJSON))
	if err != nil {
		return fmt.Errorf("%w: %w", ErrCredentialValidation, err)
	}

	// Check if credential already exists (unless force is used)
	if !force {
		_, err := prov.Get(credentialName)
		if err == nil {
			return fmt.Errorf("%w: %s", ErrCredentialAlreadyExists, credentialName)
		}
	}

	// Store in password manager
	err = prov.Set(credentialName, validatedCredential)
	if err != nil {
		return fmt.Errorf("failed to store credential: %w", err)
	}

	// Update user to use exec plugin
	updateUserToExecPlugin(userInfo, credentialName, providerName)

	return nil
}

// updateUserToExecPlugin updates a user configuration to use the exec plugin.
func updateUserToExecPlugin(userInfo *UserInfo, credentialName, providerName string) {
	// Clear existing credentials
	userInfo.Token = ""
	userInfo.ClientCertificateData = []byte{}
	userInfo.ClientKeyData = []byte{}
	userInfo.ClientCertificate = ""
	userInfo.ClientKey = ""
	userInfo.Username = ""
	userInfo.Password = ""
	userInfo.AuthProvider = nil

	// Set up exec plugin
	userInfo.Exec = &api.ExecConfig{
		APIVersion:         "client.authentication.k8s.io/v1beta1",
		Command:            applicationName,
		Args:               []string{providerName, credentialName},
		ProvideClusterInfo: true,
		InteractiveMode:    api.NeverExecInteractiveMode,
	}
}

// writeKubeconfig writes a kubeconfig to a file.
func writeKubeconfig(path string, kubeconfig *api.Config) error {
	return clientcmd.WriteToFile(*kubeconfig, path)
}

// getAvailableProviders returns a list of available provider names.
func getAvailableProviders() []string {
	providers := registry.GetAllProviders()

	var names []string

	seen := make(map[string]bool)

	for _, prov := range providers {
		// Only include primary names (not aliases)
		if !seen[prov.Name()] {
			names = append(names, prov.Name())
			seen[prov.Name()] = true
		}
	}

	return names
}
