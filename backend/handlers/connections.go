package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"time"

	"konga-backend/db"
	"konga-backend/models"
	"konga-backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

type CreateConnectionRequest struct {
	Name         string `json:"name" binding:"required"`
	KongAdminURL string `json:"kong_admin_url" binding:"required"`
	KongProxyURL string `json:"kong_proxy_url"`
	Type         string `json:"type"` // key_auth, jwt, basic_auth, default
	KongAPIKey   string `json:"kong_api_key"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	JWTAlgorithm string `json:"jwt_algorithm"`
	JWTKey       string `json:"jwt_key"`
	JWTSecret    string `json:"jwt_secret"`
	NetdataURL   string `json:"netdata_url"`
}

// GetConnections lists all connections, sanitizing sensitive credentials for non-admins
func GetConnections(c *gin.Context) {
	var nodes []models.KongNode
	if err := db.DB.Find(&nodes).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to fetch connections"})
		return
	}

	// Check if user is admin
	isAdmin := false
	if userVal, exists := c.Get("user"); exists {
		if user, ok := userVal.(*models.User); ok {
			isAdmin = user.Admin || user.Role == "admin" || user.Role == "superadmin"
		}
	}

	// Security: If not admin, sanitize sensitive credentials from output
	if !isAdmin {
		for i := range nodes {
			nodes[i].KongAPIKey = ""
			nodes[i].Password = ""
			nodes[i].JWTSecret = ""
			nodes[i].JWTKey = ""
			nodes[i].Username = ""
		}
	}

	c.JSON(http.StatusOK, nodes)
}

// CreateConnection saves a new connection
func CreateConnection(c *gin.Context) {
	var req CreateConnectionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid request fields", "error": err.Error()})
		return
	}

	now := time.Now()
	node := models.KongNode{
		Name:               req.Name,
		KongAdminURL:       req.KongAdminURL,
		KongProxyURL:       req.KongProxyURL,
		Type:               req.Type,
		KongAPIKey:         req.KongAPIKey,
		Username:           req.Username,
		Password:           req.Password,
		JWTAlgorithm:       req.JWTAlgorithm,
		JWTKey:             req.JWTKey,
		JWTSecret:          req.JWTSecret,
		NetdataURL:         req.NetdataURL,
		Active:             false,
		KongVersion:        "3.9.2", // Default to newest
		HealthCheckDetails: datatypes.JSON("{}"),    // Must be a valid JSON string for Postgres JSON column
		CreatedAt:          now,
		UpdatedAt:          now,
	}

	if node.Type == "" {
		node.Type = "default"
	}

	if err := db.DB.Create(&node).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to create connection"})
		return
	}

	// If the current user does not have an active node, automatically activate this new connection
	userVal, exists := c.Get("user")
	if exists {
		user := userVal.(*models.User)
		if user.Node == nil || *user.Node == 0 {
			nodeID := node.ID
			nodeIDStr := strconv.FormatUint(uint64(nodeID), 10)
			user.Node = &nodeID
			user.NodeID = nodeIDStr
			nodeCopy := node
			if !user.Admin && user.Role != "admin" && user.Role != "superadmin" {
				models.SanitizeNodeCredentials(&nodeCopy)
			}
			user.NodeObj = &nodeCopy
			db.DB.Model(user).Updates(map[string]interface{}{
				"node":    nodeID,
				"node_id": nodeIDStr,
			})
			db.DB.Model(&node).Update("active", true)
			node.Active = true
		}
	}

	auditReq := req
	if auditReq.KongAPIKey != "" {
		auditReq.KongAPIKey = "******"
	}
	if auditReq.Password != "" {
		auditReq.Password = "******"
	}
	if auditReq.JWTSecret != "" {
		auditReq.JWTSecret = "******"
	}

	recordConnectionAuditAndNotify(c, "POST", "connections", "/api/connections", node.Name, "Connection created: "+node.Name, "mdi-lan-connect", auditReq)

	c.JSON(http.StatusCreated, node)
}

// DeleteConnection deletes a connection
func DeleteConnection(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid connection ID"})
		return
	}

	// Begin TX
	tx := db.DB.Begin()

	// Clear active connection reference for all users using this node
	if err := tx.Model(&models.User{}).Where("node = ?", uint(id)).Updates(map[string]interface{}{
		"node":    nil,
		"node_id": "",
	}).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update user connection references"})
		return
	}

	if err := tx.Delete(&models.KongNode{}, uint(id)).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to delete connection"})
		return
	}

	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to commit node deletion"})
		return
	}

	recordConnectionAuditAndNotify(c, "DELETE", "connections", "/api/connections/"+idStr, "unknown", "Connection deleted: ID "+idStr, "mdi-delete-outline", map[string]string{"id": idStr})

	c.JSON(http.StatusOK, gin.H{"message": "Connection deleted successfully"})
}

// DeactivateConnection clears the user's active node
func DeactivateConnection(c *gin.Context) {
	userVal, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "Unauthorized"})
		return
	}
	user := userVal.(*models.User)

	tx := db.DB.Begin()
	user.Node = nil
	user.NodeID = ""
	user.NodeObj = nil
	if err := tx.Model(user).Updates(map[string]interface{}{
		"node":    nil,
		"node_id": "",
	}).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to deactivate connection"})
		return
	}

	if err := tx.Model(&models.KongNode{}).Where("active = ?", true).Update("active", false).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update connection states", "error": err.Error()})
		return
	}

	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to commit deactivation"})
		return
	}

	recordConnectionAuditAndNotify(c, "POST", "connections", "/api/connections/deactivate", "none", "Connection deactivated", "mdi-lan-disconnect", map[string]bool{"active": false})

	c.JSON(http.StatusOK, gin.H{"message": "Connection deactivated successfully"})
}

// ActivateConnection updates user's default node ID
func ActivateConnection(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid connection ID"})
		return
	}

	// Verify node exists
	var node models.KongNode
	if err := db.DB.First(&node, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "Connection node not found"})
		return
	}

	// Get user context
	userVal, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "Unauthorized"})
		return
	}
	user := userVal.(*models.User)

	// Begin TX
	tx := db.DB.Begin()

	// Update user's active node
	nodeID := uint(id)
	nodeIDStr := strconv.FormatUint(uint64(nodeID), 10)
	user.Node = &nodeID
	user.NodeID = nodeIDStr
	nodeCopy := node
	if !user.Admin && user.Role != "admin" && user.Role != "superadmin" {
		models.SanitizeNodeCredentials(&nodeCopy)
	}
	user.NodeObj = &nodeCopy
	if err := tx.Model(user).Updates(map[string]interface{}{
		"node":    nodeID,
		"node_id": nodeIDStr,
	}).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to activate connection for user", "error": err.Error()})
		return
	}

	// Deactivate all nodes and activate this one (optional for display status)
	if err := tx.Model(&models.KongNode{}).Where("id <> ?", nodeID).Update("active", false).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update connection states", "error": err.Error()})
		return
	}
	if err := tx.Model(&node).Update("active", true).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to activate connection node", "error": err.Error()})
		return
	}

	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to commit activation", "error": err.Error()})
		return
	}

	recordConnectionAuditAndNotify(c, "POST", "connections", "/api/connections/"+idStr+"/activate", node.Name, "Connection activated: "+node.Name, "mdi-check-circle-outline", map[string]bool{"active": true})

	c.JSON(http.StatusOK, gin.H{"message": "Connection activated successfully", "node": node})
}

type UpdateConnectionRequest struct {
	Name         string `json:"name"`
	KongAdminURL string `json:"kong_admin_url"`
	KongProxyURL string `json:"kong_proxy_url"`
	Type         string `json:"type"`
	KongAPIKey   string `json:"kong_api_key"`
	Username     string `json:"username"`
	Password     string `json:"password"`
	JWTAlgorithm string `json:"jwt_algorithm"`
	JWTKey       string `json:"jwt_key"`
	JWTSecret    string `json:"jwt_secret"`
	NetdataURL   string `json:"netdata_url"`
	HealthChecks *bool  `json:"health_checks"`
}

// UpdateConnection modifies an existing connection node details or settings
func UpdateConnection(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid connection ID"})
		return
	}

	var req UpdateConnectionRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid parameters", "error": err.Error()})
		return
	}

	var node models.KongNode
	if err := db.DB.First(&node, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "Connection node not found"})
		return
	}

	// Build explicit updates map — use Select to allow clearing blank string fields
	updates := map[string]interface{}{
		"updatedAt": time.Now(),
	}

	if req.Name != "" {
		updates["name"] = req.Name
	}
	if req.KongAdminURL != "" {
		updates["kong_admin_url"] = req.KongAdminURL
	}
	if req.KongProxyURL != "" {
		updates["kong_proxy_url"] = req.KongProxyURL
	}
	if req.Type != "" {
		updates["type"] = req.Type
	}
	// Only update credential fields if explicitly provided or changing auth type
	if req.KongAPIKey != "" {
		if enc, err := utils.Encrypt(req.KongAPIKey); err == nil {
			updates["kong_api_key"] = enc
		} else {
			updates["kong_api_key"] = req.KongAPIKey
		}
	} else if req.Type != "" && req.KongAPIKey == "" {
		updates["kong_api_key"] = ""
	}

	if req.Username != "" || req.Type != "" {
		updates["username"] = req.Username
	}

	if req.Password != "" {
		if enc, err := utils.Encrypt(req.Password); err == nil {
			updates["password"] = enc
		} else {
			updates["password"] = req.Password
		}
	} else if req.Type != "" && req.Password == "" {
		updates["password"] = ""
	}

	if req.JWTAlgorithm != "" {
		updates["jwt_algorithm"] = req.JWTAlgorithm
	}

	if req.JWTKey != "" {
		if enc, err := utils.Encrypt(req.JWTKey); err == nil {
			updates["jwt_key"] = enc
		} else {
			updates["jwt_key"] = req.JWTKey
		}
	} else if req.Type != "" && req.JWTKey == "" {
		updates["jwt_key"] = ""
	}

	if req.JWTSecret != "" {
		if enc, err := utils.Encrypt(req.JWTSecret); err == nil {
			updates["jwt_secret"] = enc
		} else {
			updates["jwt_secret"] = req.JWTSecret
		}
	} else if req.Type != "" && req.JWTSecret == "" {
		updates["jwt_secret"] = ""
	}
	if req.NetdataURL != "" {
		updates["netdata_url"] = req.NetdataURL
	}

	if req.HealthChecks != nil {
		updates["health_checks"] = *req.HealthChecks
		if *req.HealthChecks {
			// Mock default details if empty
			if len(node.HealthCheckDetails) == 0 {
				updates["health_check_details"] = datatypes.JSON(`{"isHealthy":true,"lastChecked":"` + time.Now().Format(time.RFC3339) + `","firstSucceeded":"` + time.Now().Format(time.RFC3339) + `"}`)
			}
		}
	}

	if err := db.DB.Model(&node).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update connection"})
		return
	}

	db.DB.First(&node, uint(id))

	auditUpdates := make(map[string]interface{})
	for k, v := range updates {
		if (k == "kong_api_key" || k == "password" || k == "jwt_secret") && v != "" {
			auditUpdates[k] = "******"
		} else {
			auditUpdates[k] = v
		}
	}

	recordConnectionAuditAndNotify(c, "PATCH", "connections", "/api/connections/"+idStr, node.Name, "Connection updated: "+node.Name, "mdi-pencil-outline", auditUpdates)

	c.JSON(http.StatusOK, node)
}

func recordConnectionAuditAndNotify(c *gin.Context, action, entity, url, nodeName, message, icon string, payload interface{}) {
	var userID *uint
	var username string = "anonymous"
	if userVal, exists := c.Get("user"); exists {
		if u, ok := userVal.(*models.User); ok {
			userID = &u.ID
			username = u.Username
		}
	}

	payloadBytes, _ := json.Marshal(payload)
	
	audit := models.AuditLog{
		IPAddress:    c.ClientIP(),
		UserID:       userID,
		Username:     username,
		Action:       action,
		Entity:       entity,
		URL:          url,
		Payload:      datatypes.JSON(payloadBytes),
		KongNodeName: nodeName,
	}
	db.DB.Create(&audit)

	notif := models.KongaNotification{
		Message:     message,
		Icon:        icon,
		State:       "connections",
		StateParams: datatypes.JSON("{}"),
		UserID:      userID,
	}
	db.DB.Create(&notif)
}
