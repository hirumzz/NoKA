package handlers

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"konga-backend/db"
	"konga-backend/models"
	"konga-backend/utils"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

type UpdateUserRequest struct {
	Username  string          `json:"username"`
	Email     string          `json:"email"`
	FirstName *string         `json:"firstName"`
	LastName  *string         `json:"lastName"`
	Avatar    *string         `json:"avatar"`
	Role      string          `json:"role"`
	Active    *bool           `json:"active"`
	Node      json.RawMessage `json:"node"`
	NodeID    *string         `json:"node_id"`
	Password  string          `json:"password"`
}

// parseFlexibleNode extracts a nullable node ID from JSON (supports null, int, {"id": N}, or numeric string).
func parseFlexibleNode(raw json.RawMessage) (*uint, bool, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" {
		return nil, true, nil
	}

	var idVal uint
	if err := json.Unmarshal(raw, &idVal); err == nil {
		if idVal == 0 {
			return nil, true, nil
		}
		return &idVal, false, nil
	}

	var strVal string
	if err := json.Unmarshal(raw, &strVal); err == nil {
		strVal = strings.TrimSpace(strVal)
		if strVal == "" || strVal == "0" {
			return nil, true, nil
		}
		parsed, err := strconv.ParseUint(strVal, 10, 32)
		if err != nil {
			return nil, false, err
		}
		v := uint(parsed)
		return &v, false, nil
	}

	var objVal struct {
		ID *uint `json:"id"`
	}
	if err := json.Unmarshal(raw, &objVal); err == nil {
		if objVal.ID == nil || *objVal.ID == 0 {
			return nil, true, nil
		}
		return objVal.ID, false, nil
	}

	return nil, false, strconv.ErrSyntax
}

// GetUserByID fetches a user by ID
func GetUserByID(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid user ID"})
		return
	}

	currentUserVal, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "Unauthorized"})
		return
	}
	currentUser := currentUserVal.(*models.User)
	isAdmin := currentUser.Admin || currentUser.Role == "admin" || currentUser.Role == "superadmin"

	// IDOR Protection: Non-admins can only view their own user profile
	if !isAdmin && currentUser.ID != uint(id) {
		c.JSON(http.StatusForbidden, gin.H{"message": "Forbidden - You can only view your own profile"})
		return
	}

	var user models.User
	if err := db.DB.First(&user, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "User not found"})
		return
	}

	c.JSON(http.StatusOK, user)
}

// DeleteUser deletes an administrator user
func DeleteUser(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid user ID"})
		return
	}

	// Verify we are not deleting ourself
	currentUserVal, exists := c.Get("user")
	if exists {
		currUser := currentUserVal.(*models.User)
		if currUser.ID == uint(id) {
			c.JSON(http.StatusBadRequest, gin.H{"message": "You cannot delete your own account"})
			return
		}
	}

	tx := db.DB.Begin()
	if err := tx.Where("\"user\" = ?", uint(id)).Delete(&models.Passport{}).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to delete user passports"})
		return
	}
	if err := tx.Delete(&models.User{}, uint(id)).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to delete user"})
		return
	}
	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to commit user deletion"})
		return
	}

	recordUserAuditAndNotify(c, "DELETE", "users", "/api/users/"+idStr, "User deleted: ID "+idStr, "mdi-account-minus", map[string]string{"id": idStr})

	c.JSON(http.StatusOK, gin.H{"message": "User deleted successfully"})
}

// UpdateUser updates user details (like role or active status)
func UpdateUser(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.ParseUint(idStr, 10, 32)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid user ID"})
		return
	}

	var req UpdateUserRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid request fields", "error": err.Error()})
		return
	}

	currentUserVal, exists := c.Get("user")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"message": "Unauthorized"})
		return
	}
	currentUser := currentUserVal.(*models.User)
	isAdmin := currentUser.Admin || currentUser.Role == "admin" || currentUser.Role == "superadmin"

	// Non-admins can only update themselves
	if !isAdmin && currentUser.ID != uint(id) {
		c.JSON(http.StatusForbidden, gin.H{"message": "Forbidden - You can only edit your own profile"})
		return
	}

	// Non-admins cannot modify roles or active status
	if !isAdmin {
		req.Role = ""
		req.Active = nil
	}

	var user models.User
	if err := db.DB.First(&user, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"message": "User not found"})
		return
	}

	updates := make(map[string]interface{})
	if req.Role != "" {
		updates["role"] = req.Role
		if req.Role == "admin" || req.Role == "superadmin" {
			updates["admin"] = true
		} else {
			updates["admin"] = false
		}
	}
	if req.Active != nil {
		updates["active"] = *req.Active
	}
	if req.Username != "" {
		updates["username"] = req.Username
	}
	if req.Email != "" {
		updates["email"] = req.Email
	}
	if req.FirstName != nil {
		updates["firstName"] = *req.FirstName
	}
	if req.LastName != nil {
		updates["lastName"] = *req.LastName
	}
	if req.Avatar != nil {
		avatarVal := strings.TrimSpace(*req.Avatar)
		if avatarVal != "" {
			lower := strings.ToLower(avatarVal)
			if !strings.HasPrefix(lower, "https://") && !strings.HasPrefix(lower, "http://") && !strings.HasPrefix(lower, "data:image/") {
				c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid avatar URL. Must be http://, https://, or data:image/"})
				return
			}
		}
		updates["avatar"] = avatarVal
	}

	if len(req.Node) > 0 {
		parsedID, cleared, err := parseFlexibleNode(req.Node)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid node value"})
			return
		}
		if cleared || parsedID == nil {
			updates["node"] = nil
			updates["node_id"] = ""
		} else {
			updates["node"] = *parsedID
			updates["node_id"] = strconv.FormatUint(uint64(*parsedID), 10)
		}
	} else if req.NodeID != nil {
		trimmed := strings.TrimSpace(*req.NodeID)
		if trimmed == "" || trimmed == "0" {
			updates["node"] = nil
			updates["node_id"] = ""
		} else {
			parsed, err := strconv.ParseUint(trimmed, 10, 32)
			if err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"message": "Invalid node_id value"})
				return
			}
			v := uint(parsed)
			updates["node"] = v
			updates["node_id"] = strconv.FormatUint(uint64(v), 10)
		}
	}

	tx := db.DB.Begin()

	if err := tx.Model(&user).Updates(updates).Error; err != nil {
		tx.Rollback()
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update user details"})
		return
	}

	// Update password if provided
	if req.Password != "" {
		if err := utils.ValidatePasswordStrength(req.Password); err != nil {
			tx.Rollback()
			c.JSON(http.StatusBadRequest, gin.H{"message": err.Error()})
			return
		}

		hashedPassword, err := utils.HashPassword(req.Password)
		if err != nil {
			tx.Rollback()
			c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to hash password"})
			return
		}
		
		// Update local passport
		if err := tx.Model(&models.Passport{}).
			Where("\"user\" = ? AND protocol = ?", user.ID, "local").
			Update("password", hashedPassword).Error; err != nil {
			tx.Rollback()
			c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to update password"})
			return
		}
	}

	if err := tx.Commit().Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"message": "Failed to commit changes"})
		return
	}

	var updatedUser models.User
	db.DB.First(&updatedUser, uint(id))

	recordUserAuditAndNotify(c, "PATCH", "users", "/api/users/"+idStr, "User updated: "+updatedUser.Username, "mdi-account-edit", updates)

	c.JSON(http.StatusOK, updatedUser)
}

func recordUserAuditAndNotify(c *gin.Context, action, entity, url, message, icon string, payload interface{}) {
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
		KongNodeName: "system",
	}
	db.DB.Create(&audit)

	notif := models.KongaNotification{
		Message:     message,
		Icon:        icon,
		State:       "users",
		StateParams: datatypes.JSON("{}"),
		UserID:      userID,
	}
	db.DB.Create(&notif)
}
