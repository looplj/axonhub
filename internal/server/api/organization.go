// 职责: 提供组织成员管理、用量和整数收支的管理接口。
// 关联文件:
//   internal/server/routes.go
//   internal/server/biz/organization.go
//   internal/server/biz/organization_wallet.go
//   internal/server/biz/organization_report.go
//   internal/server/biz/organization_token_pricing.go
// 注意事项: 路由仅接受用户 JWT，组织内的项目范围由服务端确定。

package api

import (
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/gin-gonic/gin"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz"
)

//nolint:maintidx // Route registration is kept together as the public organization API contract.\nfunc RegisterOrganizationRoutes(group *gin.RouterGroup, service *biz.OrganizationService) {
	group.GET("", func(c *gin.Context) {
		list, err := service.List(c.Request.Context())
		organizationResponse(c, http.StatusOK, list, err)
	})
	group.POST("", func(c *gin.Context) {
		var in struct {
			biz.OrganizationCreateOptions\n			Name       string `json:"name" binding:"required"`
			ProjectIDs []int  `json:"projectIDs" binding:"required"`
			biz.OrganizationCreateOptions
		}
		if !organizationBody(c, &in) {
			return
		}
		id, err := service.CreateWithOptions(c.Request.Context(), in.Name, in.ProjectIDs, in.OrganizationCreateOptions)
		organizationResponse(c, http.StatusCreated, gin.H{"id": id}, err)
	})

	org := group.Group("/:id")
	org.PUT("/archive", func(c *gin.Context) {
		var in struct {
			Archived *bool `json:"archived" binding:"required"`
		}
		if !organizationBody(c, &in) {
			return
		}
		err := service.SetArchived(c.Request.Context(), organizationID(c), *in.Archived)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.GET("/keys", func(c *gin.Context) {
		keys, err := service.OrganizationKeys(c.Request.Context(), organizationID(c))
		organizationResponse(c, http.StatusOK, keys, err)
	})
	org.POST("/projects/:project/keys", func(c *gin.Context) {
		pid, err := strconv.Atoi(c.Param("project"))
		if err != nil || pid <= 0 {
			JSONError(c, http.StatusBadRequest, errors.New("invalid project ID"))
			return
		}
		var in biz.OrganizationKeyInput
		if !organizationBody(c, &in) {
			return
		}
		key, err := service.IssueOrganizationKey(c.Request.Context(), organizationID(c), pid, in)
		organizationResponse(c, http.StatusCreated, key, err)
	})
	org.POST("/projects/:project/keys/:key/rotate", func(c *gin.Context) {
		pid, kid, ok := organizationKeyIDs(c)
		if !ok {
			return
		}
		key, err := service.RotateOrganizationKey(c.Request.Context(), organizationID(c), pid, kid)
		organizationResponse(c, http.StatusOK, key, err)
	})
	org.DELETE("/projects/:project/keys/:key", func(c *gin.Context) {
		pid, kid, ok := organizationKeyIDs(c)
		if !ok {
			return
		}
		err := service.RevokeOrganizationKey(c.Request.Context(), organizationID(c), pid, kid)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.GET("/members", func(c *gin.Context) {
		var in struct {
			After int `form:"after" binding:"min=0"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("invalid cursor"))
			return
		}
		members, err := service.Members(c.Request.Context(), organizationID(c), in.After)
		organizationResponse(c, http.StatusOK, members, err)
	})
	org.POST("/members", func(c *gin.Context) {
		var in struct {
			UserID int                     `json:"userID" binding:"gt=0"`
			Grants []biz.OrganizationGrant `json:"grants" binding:"required"`
		}
		if !organizationBody(c, &in) {
			return
		}
		err := service.AddMemberships(c.Request.Context(), organizationID(c), in.UserID, in.Grants)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.PATCH("/members/:user/roles", func(c *gin.Context) {
		uid, err := strconv.Atoi(c.Param("user"))
		if err != nil || uid <= 0 {
			JSONError(c, http.StatusBadRequest, errors.New("invalid user ID"))
			return
		}
		var in struct {
			Changes []biz.OrganizationRoleChange `json:"changes" binding:"required"`
		}
		if !organizationBody(c, &in) {
			return
		}
		err = service.ChangeRoles(c.Request.Context(), organizationID(c), uid, in.Changes)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.DELETE("/members/:user", func(c *gin.Context) {
		uid, err := strconv.Atoi(c.Param("user"))
		if err != nil || uid <= 0 {
			JSONError(c, http.StatusBadRequest, errors.New("invalid user ID"))
			return
		}
		err = service.RemoveMember(c.Request.Context(), organizationID(c), uid)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.GET("/usage/members/summary", func(c *gin.Context) {
		var in struct {
			From time.Time `form:"from" binding:"required"`
			To   time.Time `form:"to" binding:"required"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("expected RFC3339 from and to"))
			return
		}
		rows, err := service.MemberUsageSummary(c.Request.Context(), organizationID(c), in.From, in.To)
		organizationResponse(c, http.StatusOK, rows, err)
	})
	org.GET("/usage", func(c *gin.Context) {
		var in struct {
			From time.Time `form:"from" binding:"required"`
			To   time.Time `form:"to" binding:"required"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("expected RFC3339 from and to"))
			return
		}
		usage, err := service.Usage(c.Request.Context(), organizationID(c), in.From, in.To)
		organizationResponse(c, http.StatusOK, usage, err)
	})
	org.GET("/usage/quote", func(c *gin.Context) {
		var in struct {
			ProjectID int `form:"projectID" binding:"required,gt=0"`
			UsageID   int `form:"usageID" binding:"required,gt=0"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("expected a project and usage record"))
			return
		}
		units, err := service.QuoteRecordedUsage(c.Request.Context(), organizationID(c), in.ProjectID, in.UsageID)
		organizationResponse(c, http.StatusOK, gin.H{"units": units}, err)
	})
	org.GET("/reviews", func(c *gin.Context) {
		var in struct {
			After int `form:"after" binding:"min=0"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("invalid cursor"))
			return
		}
		rows, err := service.ReservationReviews(c.Request.Context(), organizationID(c), in.After)
		organizationResponse(c, http.StatusOK, rows, err)
	})
	org.POST("/reconcile", func(c *gin.Context) {
		var in struct {
			After int `json:"after" binding:"min=0"`
		}
		if !organizationBody(c, &in) {
			return
		}
		cursor, err := service.ReconcileOrganization(c.Request.Context(), organizationID(c), in.After)
		organizationResponse(c, http.StatusOK, gin.H{"cursor": cursor}, err)
	})
	org.POST("/reservations/:reservation/review", func(c *gin.Context) {
		var in struct {
			Outcome  string `json:"outcome"`
			Evidence string `json:"evidence"`
		}
		if !organizationBody(c, &in) {
			return
		}
		err := service.ResolveReservation(c.Request.Context(), organizationID(c), c.Param("reservation"), in.Outcome, in.Evidence)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.GET("/billing", func(c *gin.Context) {
		policy, err := service.BillingPolicy(c.Request.Context(), organizationID(c))
		organizationResponse(c, http.StatusOK, policy, err)
	})
	org.PUT("/billing", func(c *gin.Context) {
		var in biz.BillingPolicy
		if !organizationBody(c, &in) {
			return
		}
		err := service.SetBillingPolicy(c.Request.Context(), organizationID(c), in)
		organizationResponse(c, http.StatusNoContent, nil, err)
	})
	org.GET("/wallet", func(c *gin.Context) {
		var in struct {
			Before int `form:"before" binding:"min=0"`
		}
		if err := c.ShouldBindQuery(&in); err != nil {
			JSONError(c, http.StatusBadRequest, errors.New("invalid cursor"))
			return
		}
		wallet, err := service.Wallet(c.Request.Context(), organizationID(c), in.Before)
		organizationResponse(c, http.StatusOK, wallet, err)
	})
	org.POST("/payments", func(c *gin.Context) {
		var in biz.UnitPayment
		if !organizationBody(c, &in) {
			return
		}
		receipt, err := service.RecordPayment(c.Request.Context(), organizationID(c), in)
		organizationResponse(c, http.StatusOK, receipt, err)
	})
}

func organizationKeyIDs(c *gin.Context) (int, int, bool) {
	pid, pe := strconv.Atoi(c.Param("project"))
	kid, ke := strconv.Atoi(c.Param("key"))
	if pe != nil || ke != nil || pid <= 0 || kid <= 0 {
		JSONError(c, http.StatusBadRequest, errors.New("invalid project or key ID"))
		return 0, 0, false
	}
	return pid, kid, true
}

func organizationID(c *gin.Context) int {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		return 0
	}
	return id
}

func organizationBody(c *gin.Context, in any) bool {
	c.Request.Body = http.MaxBytesReader(c.Writer, c.Request.Body, 32<<10)
	if err := c.ShouldBindJSON(in); err != nil {
		JSONError(c, http.StatusBadRequest, errors.New("invalid organization request"))
		return false
	}
	return true
}

func organizationResponse(c *gin.Context, status int, data any, err error) {
	if err == nil {
		if status == http.StatusNoContent {
			c.Status(status)
			return
		}
		c.JSON(status, data)
		return
	}
	if coded, ok := xerrors.IsCodedError(err); ok {
		switch coded.Code {
		case xerrors.ErrCodeValidationFailed:
			status = http.StatusBadRequest
		case xerrors.ErrCodeForbidden:
			status = http.StatusForbidden
		case xerrors.ErrCodeNotFound:
			status = http.StatusNotFound
		case xerrors.ErrCodeAlreadyExists:
			status = http.StatusConflict
		default:
			status = http.StatusInternalServerError
		}
		JSONError(c, status, errors.New(coded.Message))
		return
	}
	if ent.IsNotFound(err) {
		JSONError(c, http.StatusNotFound, errors.New("organization not found"))
		return
	}
	JSONError(c, http.StatusInternalServerError, errors.New("organization operation failed"))
}
