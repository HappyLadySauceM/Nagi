package domain

import (
	"slices"

	"github.com/HappyLadySauceM/Nagi/internal/mcpaccess/contracts"
)

type Status string

const (
	Active   Status = "active"
	Disabled Status = "disabled"
	Revoked  Status = "revoked"
)

func ValidScope(scope contracts.Scope) bool {
	return scope.BotID > 0 && scope.TargetID > 0 && scope.SenderID > 0 &&
		(scope.Kind == "group" || (scope.Kind == "private" && scope.TargetID == scope.SenderID))
}

func ValidPermission(permission contracts.Permission) bool {
	switch permission {
	case contracts.SyntheticEvaluate, contracts.Regression, contracts.GenerateReply,
		contracts.MessageSearch, contracts.RealInbound, contracts.RealHistory, contracts.RealMemory, contracts.RealContextReply:
		return true
	default:
		return false
	}
}

func ToolPolicy(tool contracts.Tool) (required []contracts.Permission, real, known bool) {
	switch tool {
	case contracts.Capabilities:
		return nil, false, true
	case contracts.IntentEvaluate:
		return []contracts.Permission{contracts.SyntheticEvaluate}, false, true
	case contracts.IntentRegression:
		return []contracts.Permission{contracts.Regression, contracts.SyntheticEvaluate}, false, true
	case contracts.ReplyPreview:
		return []contracts.Permission{contracts.SyntheticEvaluate, contracts.GenerateReply}, false, true
	case contracts.SearchMessages:
		return []contracts.Permission{contracts.MessageSearch}, true, true
	case contracts.InboundList, contracts.InboundEvaluate:
		return []contracts.Permission{contracts.RealInbound}, true, true
	default:
		return nil, false, false
	}
}

func Allows(principal contracts.Principal, scope *contracts.Scope, permissions []contracts.Permission) bool {
	if scope != nil && (!ValidScope(*scope) || !slices.Contains(principal.Scopes, *scope)) {
		return false
	}
	for _, permission := range permissions {
		if !ValidPermission(permission) || !principal.Has(permission) {
			return false
		}
	}
	return true
}
