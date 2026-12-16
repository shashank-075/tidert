package schema

type SecurityBlock struct {
	CredentialsSchema *CredentialsSchemaConfig `yaml:"credentials_schema,omitempty" json:"credentials_schema,omitempty"`
}
