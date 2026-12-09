package provider

import (
	"context"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginabi"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

// Unlike HTTP operations these CPA v8.1.8 callbacks take only auth_index.
func (t transport) CodexRuntime(ctx context.Context, index string) (pluginapi.HostAuthFileEntry, error) {
	var r pluginapi.HostAuthGetRuntimeResponse
	if err := ctx.Err(); err != nil {
		return r.Auth, err
	}
	err := t.b.invoke(pluginabi.MethodHostAuthGetRuntime, pluginapi.HostAuthGetRequest{AuthIndex: index}, &r)
	return r.Auth, err
}
func (t transport) CodexFile(ctx context.Context, index string) (pluginapi.HostAuthGetResponse, error) {
	var r pluginapi.HostAuthGetResponse
	if err := ctx.Err(); err != nil {
		return r, err
	}
	err := t.b.invoke(pluginabi.MethodHostAuthGet, pluginapi.HostAuthGetRequest{AuthIndex: index}, &r)
	return r, err
}
