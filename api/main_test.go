package api

import (
	"os"
	"testing"

	logger "github.com/paaavkata/go-logger"
)

func TestMain(m *testing.M) {
	logger.Init("info", "plain", "api-test", "test", false, true, false, nil, nil)
	os.Exit(m.Run())
}
