package providers

import (
	"errors"
	"fmt"

	"gitlab.com/tinsotech/infra/browser-extensions-store/sync/internal/config"
)

// Constructor creates a provider for the supplied source configuration.
// It must return a non-nil provider on success.
type Constructor func(config.Source) (Provider, error)

// Factory selects constructors by source type. Its zero value is ready to use.
// Register constructors before sharing the factory with other goroutines.
type Factory struct {
	constructors map[config.SourceType]Constructor
}

// NewFactory registers the providers implemented by the service.
func NewFactory() (*Factory, error) {
	factory := &Factory{}
	if err := factory.Register(config.GitHub, NewGitHubProvider); err != nil {
		return nil, err
	}
	if err := factory.Register(config.GitLab, NewGitLabProvider); err != nil {
		return nil, err
	}
	return factory, nil
}

// Register adds a constructor for a supported provider type.
func (f *Factory) Register(kind config.SourceType, constructor Constructor) error {
	if !supported(kind) {
		return errors.New("unsupported provider type")
	}
	if constructor == nil {
		return fmt.Errorf("nil constructor for provider type %s", kind)
	}
	if _, exists := f.constructors[kind]; exists {
		return fmt.Errorf("constructor already registered for provider type %s", kind)
	}
	if f.constructors == nil {
		f.constructors = make(map[config.SourceType]Constructor)
	}
	f.constructors[kind] = constructor
	return nil
}

// Create uses the constructor registered for the source's configured type.
func (f *Factory) Create(source config.Source) (Provider, error) {
	if !supported(source.Type) {
		return nil, errors.New("unsupported provider type")
	}
	constructor := f.constructors[source.Type]
	if constructor == nil {
		return nil, fmt.Errorf("no constructor registered for provider type %s", source.Type)
	}
	provider, err := constructor(source)
	if err != nil {
		// Constructors can return errors containing credentials or signed URLs.
		return nil, fmt.Errorf("failed to create provider for type %s", source.Type)
	}
	if provider == nil {
		return nil, fmt.Errorf("constructor for provider type %s returned no provider", source.Type)
	}
	return provider, nil
}

func supported(kind config.SourceType) bool {
	switch kind {
	case config.GitHub, config.GitLab, config.HTTP:
		return true
	default:
		return false
	}
}
