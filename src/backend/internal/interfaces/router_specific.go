package interfaces

import (
	"context"
	"errors"

	"magitrickle/models"
)

var ErrPoliciesUnsupported = errors.New("keenetic policies are not supported on this platform")

type RouterSpecificAPI interface {
	GetIfaceAliases() (map[string]string, error)
	GetPolicies(ctx context.Context) ([]models.KeeneticPolicy, error)
}

var routerAPI RouterSpecificAPI

func init() {
	routerAPI = initRouterSpecificAPI()
}

// ListPolicies fetches Keenetic routing policies via the router-specific API.
func ListPolicies(ctx context.Context) ([]models.KeeneticPolicy, error) {
	return routerAPI.GetPolicies(ctx)
}

type DummyRouterSpecificAPI struct{}

func (DummyRouterSpecificAPI) GetIfaceAliases() (map[string]string, error) {
	return map[string]string{}, nil
}

func (DummyRouterSpecificAPI) GetPolicies(context.Context) ([]models.KeeneticPolicy, error) {
	return nil, ErrPoliciesUnsupported
}
