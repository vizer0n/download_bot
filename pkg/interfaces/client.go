package interfaces

type VideoService interface {
	GetName() string
	NewVideo(string) VideoObject
	Match(string) bool
}
