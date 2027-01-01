//go:build entware_kn

package interfaces

import "context"

var keeneticAPI = NewKeeneticRouterSpecificAPI()

func initRouterSpecificAPI() RouterSpecificAPI {
	return keeneticAPI
}

func HasKeeneticRCIToken() bool          { return keeneticAPI.HasToken() }
func SetKeeneticRCIToken(t string) error { return keeneticAPI.SetToken(t) }
func DeleteKeeneticRCIToken() error      { return keeneticAPI.DeleteToken() }
func ListKeeneticClients(ctx context.Context) (map[string]string, error) {
	return keeneticAPI.GetClients(ctx)
}
