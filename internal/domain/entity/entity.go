// Package entity is the single home for pure business objects shared across
// the flat clean-architecture layers. It re-exports the existing domain
// packages under stable aliases so router -> handler -> usecase ->
// repository code can depend on one narrow package without importing
// individual domain subpackages.
package entity

import (
	"github.com/phongsathornpt/kokekokkor/internal/domain/catalog"
	"github.com/phongsathornpt/kokekokkor/internal/domain/credential"
	"github.com/phongsathornpt/kokekokkor/internal/domain/llm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/mitm"
	"github.com/phongsathornpt/kokekokkor/internal/domain/oauth"
	"github.com/phongsathornpt/kokekokkor/internal/domain/provider"
	"github.com/phongsathornpt/kokekokkor/internal/domain/responsestate"
)

type MITMTool = mitm.Tool
type MITMToolInfo = mitm.ToolInfo
type MITMStatus = mitm.Status

type Provider = catalog.Provider
type RouteTarget = catalog.RouteTarget
type Snapshot = catalog.Snapshot
type Protocol = provider.Protocol
type Target = provider.Target
type CredentialRef = credential.Ref
type CredentialKind = credential.Kind
type OAuthProvider = oauth.Provider
type PendingAuthorization = oauth.PendingAuthorization
type Authorization = oauth.Authorization
type TokenSet = oauth.TokenSet
type ResponseRecord = responsestate.Record
type Conversation = responsestate.Conversation

type Role = llm.Role
type ContentBlock = llm.ContentBlock
type Message = llm.Message
type Tool = llm.Tool
type Request = llm.Request
type Response = llm.Response
type Usage = llm.Usage

const (
	ProtocolOpenAI    = provider.ProtocolOpenAI
	ProtocolAnthropic = provider.ProtocolAnthropic
	ProtocolGemini    = provider.ProtocolGemini
)
