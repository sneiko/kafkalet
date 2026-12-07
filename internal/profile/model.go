package profile

// Profile groups broker connections that belong to one environment (prod, staging, dev).
// Only one profile is active at a time.
type Profile struct {
	ID      string   `json:"id"`
	Name    string   `json:"name"`
	Brokers []Broker `json:"brokers"`
}

// NamedCredential is a named set of SASL credentials for a broker.
// Multiple credentials allow different users/ACLs on the same cluster.
type NamedCredential struct {
	ID   string     `json:"id"`
	Name string     `json:"name"`
	SASL SASLConfig `json:"sasl"`
}

// TopicGroup is a user-defined grouping of topics within a broker.
type TopicGroup struct {
	ID     string   `json:"id"`
	Name   string   `json:"name"`
	Topics []string `json:"topics"`
}

// Broker is a Kafka cluster connection config within a profile.
type Broker struct {
	ID                  string               `json:"id"`
	Name                string               `json:"name"`
	Addresses           []string             `json:"addresses"` // host:port bootstrap servers
	SASL                SASLConfig           `json:"sasl"`
	TLS                 TLSConfig            `json:"tls"`
	SchemaRegistry      SchemaRegistryConfig `json:"schemaRegistry"`
	Credentials         []NamedCredential    `json:"credentials,omitempty"`
	ActiveCredentialID  string               `json:"activeCredentialID,omitempty"`
	TopicGroups         []TopicGroup         `json:"topicGroups,omitempty"`
	PinnedTopics        []string             `json:"pinnedTopics,omitempty"`
}

// SchemaRegistryConfig holds connection settings for a Confluent-compatible Schema Registry.
// The password (for HTTP Basic auth) lives in the OS keychain.
type SchemaRegistryConfig struct {
	URL      string    `json:"url"`      // e.g. http://localhost:8081; empty = disabled
	Username string    `json:"username"` // optional, for Basic auth
	TLS      TLSConfig `json:"tls"`      // TLS settings for HTTPS Schema Registry
}

// SASLConfig holds SASL auth params. The password/token lives in the OS keychain.
//
// For PLAIN / SCRAM-*: Username + password in keychain.
// For OAUTHBEARER:
//   - OAuthTokenURL empty  → static Bearer token stored in keychain
//   - OAuthTokenURL set    → client_credentials flow: OAuthClientID + client secret in keychain
type SASLConfig struct {
	Mechanism     string   `json:"mechanism"`               // PLAIN | SCRAM-SHA-256 | SCRAM-SHA-512 | OAUTHBEARER
	Username      string   `json:"username"`                // not used for OAUTHBEARER
	OAuthTokenURL string   `json:"oauthTokenURL,omitempty"` // token endpoint for client_credentials flow
	OAuthClientID string   `json:"oauthClientID,omitempty"` // client_id for client_credentials flow
	OAuthScopes     []string          `json:"oauthScopes,omitempty"`     // requested scopes
	OAuthExtensions map[string]string `json:"oauthExtensions,omitempty"` // SASL OAUTHBEARER extensions (e.g. identityPoolId, logicalCluster)
}

// TLSConfig holds TLS settings. Cert paths point to PEM files on disk.
type TLSConfig struct {
	Enabled            bool   `json:"enabled"`
	InsecureSkipVerify bool   `json:"insecureSkipVerify"` // dev only
	CACertPath         string `json:"caCertPath"`
	ClientCertPath     string `json:"clientCertPath"`
	ClientKeyPath      string `json:"clientKeyPath"`
	TruststorePath     string `json:"truststorePath"` // JKS or PKCS12 file path
	// TruststorePassword is only carried in memory/IPC (form → backend, test
	// connection). It is persisted in the keychain; Store scrubs it before
	// writing profiles.json.
	TruststorePassword string `json:"truststorePassword"`
}
