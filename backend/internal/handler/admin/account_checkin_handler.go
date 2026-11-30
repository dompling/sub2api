package admin

import (
	"strconv"

	"github.com/Wei-Shaw/sub2api/internal/pkg/response"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/gin-gonic/gin"
)

type AccountCheckinHandler struct {
	checkins      *service.AccountCheckinService
	notifications *service.NotificationCenter
}

func NewAccountCheckinHandler(checkins *service.AccountCheckinService, notifications *service.NotificationCenter) *AccountCheckinHandler {
	return &AccountCheckinHandler{checkins: checkins, notifications: notifications}
}
func (h *AccountCheckinHandler) List(c *gin.Context) {
	v, err := h.checkins.List(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Unable to load check-in tasks")
		return
	}
	response.Success(c, v)
}
func (h *AccountCheckinHandler) Save(c *gin.Context) {
	var v service.CheckinTask
	if c.ShouldBindJSON(&v) != nil || len(v.AccountIDs) == 0 {
		response.BadRequest(c, "Invalid check-in task")
		return
	}
	saved, err := h.checkins.Save(c.Request.Context(), v)
	if err != nil {
		response.BadRequest(c, "Unable to save task; check provider, account and time")
		return
	}
	response.Success(c, saved)
}
func (h *AccountCheckinHandler) Delete(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid task ID")
		return
	}
	if err = h.checkins.Delete(c.Request.Context(), id); err != nil {
		response.InternalError(c, "Unable to delete task")
		return
	}
	response.Success(c, nil)
}
func (h *AccountCheckinHandler) Run(c *gin.Context) {
	id, err := strconv.ParseInt(c.Param("id"), 10, 64)
	if err != nil || id <= 0 {
		response.BadRequest(c, "Invalid task ID")
		return
	}
	v, err := h.checkins.RunManual(c.Request.Context(), id)
	if err != nil {
		response.BadRequest(c, "Unable to run task; verify the account and task")
		return
	}
	response.Success(c, v)
}
func (h *AccountCheckinHandler) History(c *gin.Context) {
	v, err := h.checkins.History(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Unable to load check-in records")
		return
	}
	response.Success(c, v)
}
func (h *AccountCheckinHandler) GetNotificationSettings(c *gin.Context) {
	v, err := h.notifications.GetSettings(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Unable to load notification settings")
		return
	}
	response.Success(c, v)
}
func (h *AccountCheckinHandler) SaveNotificationSettings(c *gin.Context) {
	var v service.NotificationSettingsUpdate
	if c.ShouldBindJSON(&v) != nil {
		response.BadRequest(c, "Invalid notification settings")
		return
	}
	if err := h.notifications.UpdateSettings(c.Request.Context(), v); err != nil {
		response.BadRequest(c, "Unable to save settings; verify Telegram token and chat ID")
		return
	}
	response.Success(c, nil)
}
func (h *AccountCheckinHandler) TestNotification(c *gin.Context) {
	if err := h.notifications.Test(c.Request.Context()); err != nil {
		response.BadRequest(c, "Enable and save Telegram settings first")
		return
	}
	response.Success(c, nil)
}
func (h *AccountCheckinHandler) NotificationHistory(c *gin.Context) {
	v, err := h.notifications.History(c.Request.Context())
	if err != nil {
		response.InternalError(c, "Unable to load delivery records")
		return
	}
	response.Success(c, v)
}
