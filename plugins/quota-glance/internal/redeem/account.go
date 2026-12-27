package redeem

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"strings"
)

// These are the only paths that select a Codex credential or account.
// Repeated labels and other metadata do not affect routing.
type routingFields map[string]routingFields

var credentialFields = routingFields{
	"access_token": nil, "id_token": nil, "account_id": nil, "chatgpt_account_id": nil,
	"tokens": {
		"access_token": nil, "id_token": nil, "account_id": nil, "chatgpt_account_id": nil,
	},
}

var claimFields = routingFields{
	"https://api.openai.com/auth.chatgpt_account_id": nil,
	"https://api.openai.com/auth":                    {"chatgpt_account_id": nil},
	"chatgpt_account_id":                             nil,
}

// The caller already validated the JSON. Check the original member names
// because unmarshalling into a map keeps only the last copy. Decode each
// name before comparing so escaped spellings cannot hide a duplicate.
func checkRoutingFields(raw []byte, fields routingFields) error {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if start, err := dec.Token(); err != nil || start != json.Delim('{') {
		return nil // a null or non-object field supplied no nested hints
	}
	seen := make(map[string]bool, len(fields))
	var value json.RawMessage
	for dec.More() {
		name, err := dec.Token()
		if err != nil || dec.Decode(&value) != nil {
			return ErrNoAccountID
		}
		key, _ := name.(string)
		child, used := fields[key]
		if !used {
			continue
		}
		if seen[key] {
			if key == "access_token" {
				return ErrNoAccessToken
			}
			return ErrNoAccountID
		}
		seen[key] = true
		if child != nil {
			if err := checkRoutingFields(value, child); err != nil {
				return err
			}
		}
	}
	return nil
}

func firstTokenField(root, nested map[string]any, key string) string {
	if value := claimString(root, key); value != "" {
		return value
	}
	return claimString(nested, key)
}

// Quota Cache reads root fields, then tokens, then the first ID token's
// claims. For a spend, require the nonblank routing hints to agree. Neither
// the inventory request nor the consume may go to an ambiguous account.
func codexAccountID(root, nested map[string]any) string {
	token := firstTokenField(root, nested, "id_token")
	hints := []string{
		claimString(root, "account_id"), claimString(root, "chatgpt_account_id"),
		claimString(nested, "account_id"), claimString(nested, "chatgpt_account_id"),
	}
	ids, err := tokenAccountIDs(token)
	if err != nil {
		return ""
	}
	hints = append(hints, ids...)
	var account string
	for _, id := range hints {
		if id != "" {
			account = id
			break
		}
	}
	if account == "" {
		return ""
	}

	// A second token can contradict the selected account, but must never
	// supply an ID that Quota Cache would not have found.
	if other := claimString(nested, "id_token"); other != "" && other != token {
		ids, err := tokenAccountIDs(other)
		if err != nil {
			return ""
		}
		hints = append(hints, ids...)
	}
	for _, id := range hints {
		if id != "" && id != account {
			return ""
		}
	}
	return account
}

// An unreadable token supplies no hints. Repeated routing fields in a
// readable token are ambiguous even if a separate account ID is present.
// Unverified claims confer no authority.
func tokenAccountIDs(idToken string) ([]string, error) {
	parts := strings.Split(idToken, ".")
	if len(parts) < 2 {
		return nil, nil
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return nil, nil
	}
	var claims map[string]any
	if json.Unmarshal(payload, &claims) != nil {
		return nil, nil
	}
	if err := checkRoutingFields(payload, claimFields); err != nil {
		return nil, err
	}
	auth, _ := claims["https://api.openai.com/auth"].(map[string]any)
	return []string{
		claimString(claims, "https://api.openai.com/auth.chatgpt_account_id"),
		claimString(auth, "chatgpt_account_id"), claimString(claims, "chatgpt_account_id"),
	}, nil
}

func claimString(claims map[string]any, key string) string {
	value, _ := claims[key].(string)
	return strings.TrimSpace(value)
}
