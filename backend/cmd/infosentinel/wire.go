//go:build wireinject
// +build wireinject

// wire.go declares the wire injectors; the actual construction code is generated into wire_gen.go
// by the wire tool.
//
// Regenerate with: make wire (which runs hack/wire.sh)
//
//	initApp  the long-running serve application (kratos app)
//	initCLI  dependencies for the run / list / migrate subcommands
package main

import (
	"github.com/go-kratos/kratos/v2"
	"github.com/google/wire"

	"github.com/tomasgdl/infosentinel/backend/internal/config"
	"github.com/tomasgdl/infosentinel/backend/internal/repository/data"
	"github.com/tomasgdl/infosentinel/backend/pkg/logger"
)

// initApp builds the long-running serve application.
func initApp(cfgPath string) (*kratos.App, func(), error) {
	wire.Build(config.ProviderSet, logger.ProviderSet, data.ProviderSet, appProviderSet)
	return nil, nil, nil
}

// initCLI builds the dependencies of the CLI subcommands (bootstrap config + data layer + logger + secret resolver).
func initCLI(cfgPath string) (*cliApp, func(), error) {
	wire.Build(config.ProviderSet, logger.ProviderSet, data.ProviderSet, cliProviderSet)
	return nil, nil, nil
}
