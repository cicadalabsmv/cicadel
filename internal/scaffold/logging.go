package scaffold

const starterLogging = `package project
import("log/slog";"os";"fmt";"github.com/cicadalabsmv/cicadel/pkg/observability")
// ConfigureLogging is the application-owned logging configuration.
func ConfigureLogging()(*slog.Logger,error){level:=new(slog.LevelVar);if raw:=os.Getenv("CICADEL_LOG_LEVEL");raw!=""{if err:=level.UnmarshalText([]byte(raw));err!=nil{return nil,fmt.Errorf("invalid CICADEL_LOG_LEVEL")}};format:=os.Getenv("CICADEL_LOG_FORMAT");if format==""{format="json"};return observability.NewLogger(observability.Logging{Output:os.Stderr,Format:format,Level:level})}
`
