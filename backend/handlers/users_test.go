package handlers

import (
	"encoding/json"
	"testing"

	"konga-backend/models"
)

func TestParseFlexibleNode(t *testing.T) {
	cases := []struct {
		name        string
		raw         string
		wantID      uint
		wantCleared bool
		wantErr     bool
	}{
		{name: "null", raw: `null`, wantCleared: true},
		{name: "zero_int", raw: `0`, wantCleared: true},
		{name: "int", raw: `17`, wantID: 17},
		{name: "numeric_string", raw: `"17"`, wantID: 17},
		{name: "empty_string", raw: `""`, wantCleared: true},
		{name: "object_with_id", raw: `{"id": 17, "name": "prod"}`, wantID: 17},
		{name: "object_zero_id", raw: `{"id": 0}`, wantCleared: true},
		{name: "invalid_string", raw: `"abc"`, wantErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotID, cleared, err := parseFlexibleNode(json.RawMessage(tc.raw))
			if (err != nil) != tc.wantErr {
				t.Fatalf("expected err=%v, got %v", tc.wantErr, err)
			}
			if tc.wantErr {
				return
			}
			if cleared != tc.wantCleared {
				t.Fatalf("expected cleared=%v, got %v", tc.wantCleared, cleared)
			}
			if !tc.wantCleared {
				if gotID == nil || *gotID != tc.wantID {
					t.Fatalf("expected id=%d, got %v", tc.wantID, gotID)
				}
			}
		})
	}
}

func TestUserJSONContract(t *testing.T) {
	fk := uint(17)
	createdBy := uint(1)
	updatedBy := uint(18)
	node := models.KongNode{
		ID:            17,
		Name:          "kong-prod",
		Type:          "key_auth",
		KongAdminURL:  "http://kong:8001",
		KongAPIKey:    "secret-key",
		Active:        true,
		CreatedUserID: &createdBy,
		UpdatedUserID: &updatedBy,
	}

	user := models.User{
		ID:            1,
		Username:      "rifki",
		Email:         "rifki@eraspace.id",
		Role:          "admin",
		Admin:         true,
		Active:        true,
		NodeID:        "17",
		Node:          &fk,
		NodeObj:       &node,
		CreatedUserID: &createdBy,
		UpdatedUserID: &updatedBy,
	}

	data, err := json.Marshal(user)
	if err != nil {
		t.Fatalf("failed to marshal user: %v", err)
	}

	var decoded map[string]interface{}
	if err := json.Unmarshal(data, &decoded); err != nil {
		t.Fatalf("failed to unmarshal user JSON: %v", err)
	}

	if decoded["node_id"] != "17" {
		t.Fatalf("expected node_id '17', got %#v", decoded["node_id"])
	}
	if decoded["createdUser"] != float64(1) || decoded["updatedUser"] != float64(18) {
		t.Fatalf("unexpected user createdUser/updatedUser: %#v / %#v", decoded["createdUser"], decoded["updatedUser"])
	}
	nodeObj, ok := decoded["node"].(map[string]interface{})
	if !ok {
		t.Fatalf("expected node to be JSON object, got %#v", decoded["node"])
	}
	if nodeObj["id"] != float64(17) || nodeObj["name"] != "kong-prod" {
		t.Fatalf("unexpected node object contents: %#v", nodeObj)
	}
	if nodeObj["createdUser"] != float64(1) || nodeObj["updatedUser"] != float64(18) {
		t.Fatalf("unexpected node createdUser/updatedUser: %#v / %#v", nodeObj["createdUser"], nodeObj["updatedUser"])
	}

	models.SanitizeNodeCredentials(&node)
	if node.KongAPIKey != "" {
		t.Fatalf("expected KongAPIKey to be sanitized, got %q", node.KongAPIKey)
	}
}
