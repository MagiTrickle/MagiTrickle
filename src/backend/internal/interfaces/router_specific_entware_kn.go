//go:build entware_kn

package interfaces

var keeneticAPI = NewKeeneticRouterSpecificAPI()

func initRouterSpecificAPI() RouterSpecificAPI {
	return keeneticAPI
}

func HasKeeneticRCIToken() bool           { return keeneticAPI.HasToken() }
func SetKeeneticRCIToken(t string) error  { return keeneticAPI.SetToken(t) }
func DeleteKeeneticRCIToken() error       { return keeneticAPI.DeleteToken() }
