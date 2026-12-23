package service

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"sort"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/tidwall/gjson"
)

const (
	// NewAPI credentials are stored in accounts.credentials; only the forwarding
	// api_key is used by the gateway, so the dashboard token lives alongside it.
	NewAPIAccessTokenCredentialKey = "newapi_access_token"
	NewAPIUserIDCredentialKey      = "newapi_user_id"

	// Mode flag and the admin-selected group live in accounts.extra.
	NewAPIUpstreamEnabledExtraKey = "newapi_upstream_enabled"
	NewAPIGroupExtraKey           = "newapi_group"
)

var (
	ErrNewAPIUpstreamIncomplete = infraerrors.BadRequest(
		"NEWAPI_UPSTREAM_INCOMPLETE",
		"NewAPI mode requires an access token, a user ID and a selected group",
	)
	ErrNewAPIGroupListFailed = infraerrors.New(
		http.StatusBadGateway,
		"NEWAPI_GROUP_LIST_FAILED",
		"Could not read groups from the NewAPI upstream",
	)
)

// NewAPIGroupInfo is one selectable group from NewAPI's self/groups response.
type NewAPIGroupInfo struct {
	Name        string  `json:"name"`
	Ratio       float64 `json:"ratio"`
	Description string  `json:"description,omitempty"`
}

// readNewAPIBoolExtra tolerates both real JSON booleans and string forms so an
// older/test caller cannot silently drop the mode flag.
func readNewAPIBoolExtra(extra map[string]any, key string) bool {
	raw, ok := extra[key]
	if !ok {
		return false
	}
	switch value := raw.(type) {
	case bool:
		return value
	case string:
		return strings.EqualFold(strings.TrimSpace(value), "true")
	default:
		return false
	}
}

// isNewAPIUpstreamEnabled reports only the mode flag, regardless of whether the
// rest of the configuration is complete.
func isNewAPIUpstreamEnabled(account *Account) bool {
	return account != nil && readNewAPIBoolExtra(account.Extra, NewAPIUpstreamEnabledExtraKey)
}

// newAPIUpstreamConfigComplete is the completeness gate shared by create and
// update. Rate sync is only meaningful when all three fields are present.
func newAPIUpstreamConfigComplete(accountType string, credentials map[string]any, group string) bool {
	if accountType != AccountTypeAPIKey {
		return false
	}
	accessToken := ""
	userID := ""
	if credentials != nil {
		accessToken, _ = credentials[NewAPIAccessTokenCredentialKey].(string)
		userID, _ = credentials[NewAPIUserIDCredentialKey].(string)
	}
	return strings.TrimSpace(accessToken) != "" &&
		strings.TrimSpace(userID) != "" &&
		strings.TrimSpace(group) != ""
}

// newAPIUpstreamIdentity captures the NewAPI-specific fields so a token/user-ID/
// group swap can invalidate the cached billing snapshot on update.
func newAPIUpstreamIdentity(account *Account) map[string]any {
	identity := map[string]any{
		NewAPIUpstreamEnabledExtraKey:  nil,
		NewAPIGroupExtraKey:            nil,
		NewAPIAccessTokenCredentialKey: nil,
		NewAPIUserIDCredentialKey:      nil,
	}
	if account == nil {
		return identity
	}
	if account.Extra != nil {
		if value, ok := account.Extra[NewAPIUpstreamEnabledExtraKey]; ok {
			identity[NewAPIUpstreamEnabledExtraKey] = value
		}
		if value, ok := account.Extra[NewAPIGroupExtraKey]; ok {
			identity[NewAPIGroupExtraKey] = value
		}
	}
	if account.Credentials != nil {
		if value, ok := account.Credentials[NewAPIAccessTokenCredentialKey]; ok {
			identity[NewAPIAccessTokenCredentialKey] = value
		}
		if value, ok := account.Credentials[NewAPIUserIDCredentialKey]; ok {
			identity[NewAPIUserIDCredentialKey] = value
		}
	}
	return identity
}

func isNewAPIUpstreamAccount(account *Account) bool {
	return account != nil &&
		account.Type == AccountTypeAPIKey &&
		isNewAPIUpstreamEnabled(account) &&
		strings.TrimSpace(account.GetCredential(NewAPIAccessTokenCredentialKey)) != "" &&
		strings.TrimSpace(account.GetCredential(NewAPIUserIDCredentialKey)) != "" &&
		strings.TrimSpace(account.GetExtraString(NewAPIGroupExtraKey)) != ""
}

// newAPIGroupsURL maps a base URL to NewAPI's dashboard groups endpoint.
// NewAPI installs usually configure base_url with or without the /v1 suffix;
// this endpoint is not part of the OpenAI-compatible prefix.
func newAPIGroupsURL(baseURL string) string {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	baseURL = strings.TrimSuffix(baseURL, "/v1")
	baseURL = strings.TrimRight(baseURL, "/")
	return baseURL + "/api/user/self/groups"
}

// ListNewAPIGroups fetches the groups visible to the configured NewAPI user.
func (s *UpstreamBillingProbeService) ListNewAPIGroups(ctx context.Context, account *Account) ([]NewAPIGroupInfo, error) {
	accessToken := strings.TrimSpace(account.GetCredential(NewAPIAccessTokenCredentialKey))
	userID := strings.TrimSpace(account.GetCredential(NewAPIUserIDCredentialKey))
	if accessToken == "" || userID == "" {
		return nil, ErrNewAPIUpstreamIncomplete
	}
	body, err := s.doUpstreamDashboardGet(ctx, account, newAPIGroupsURL, map[string]string{
		"Authorization": accessToken,
		"New-Api-User":  userID,
	})
	if err != nil {
		return nil, err
	}
	data := gjson.GetBytes(body, "data")
	if !data.Exists() || data.Type != gjson.JSON {
		return nil, errors.New("invalid_groups_response")
	}
	groups := make([]NewAPIGroupInfo, 0)
	data.ForEach(func(key, value gjson.Result) bool {
		name := key.String()
		ratioResult := value.Get("ratio")
		if name == "" || !ratioResult.Exists() || ratioResult.Type != gjson.Number {
			return true
		}
		ratio := ratioResult.Float()
		if ratio <= 0 || math.IsNaN(ratio) || math.IsInf(ratio, 0) {
			return true
		}
		groups = append(groups, NewAPIGroupInfo{
			Name:        name,
			Ratio:       ratio,
			Description: value.Get("desc").String(),
		})
		return true
	})
	sort.Slice(groups, func(i, j int) bool { return groups[i].Name < groups[j].Name })
	return groups, nil
}

// fetchNewAPIBilling turns the selected NewAPI group ratio into the standard
// billing payload consumed by the existing probe/snapshot/rate-sync pipeline.
func (s *UpstreamBillingProbeService) fetchNewAPIBilling(ctx context.Context, account *Account, now time.Time) (upstreamBillingReply, error) {
	var result upstreamBillingReply
	groups, err := s.ListNewAPIGroups(ctx, account)
	if err != nil {
		return result, err
	}
	selected := strings.TrimSpace(account.GetExtraString(NewAPIGroupExtraKey))
	for _, group := range groups {
		if group.Name != selected {
			continue
		}
		payload, err := json.Marshal(map[string]any{
			"object":                    "sub2api.key_billing",
			"schema_version":            1,
			"billing_scope":             "token",
			"group_rate_multiplier":     group.Ratio,
			"resolved_rate_multiplier":  group.Ratio,
			"peak_rate_enabled":         false,
			"effective_rate_multiplier": group.Ratio,
			"observed_at":               now.UTC().Format(time.RFC3339Nano),
			"group_name":                group.Name,
			"group_description":         group.Description,
		})
		if err != nil {
			return result, err
		}
		result.status = http.StatusOK
		result.body = payload
		return result, nil
	}
	return result, errors.New("selected_group_unavailable")
}
