package router

import (
	"errors"
	"net/http"

	"github.com/gin-gonic/gin"

	"github.com/Tencent/WeKnora/internal/application/access"
	"github.com/Tencent/WeKnora/internal/logger"
)

func existingQuestionAccess(c *gin.Context) {
	c.Request = c.Request.WithContext(access.WithQuestionRetrieval(c.Request.Context()))
	c.Next()
}

func documentAction(operation access.DocumentOperation) gin.HandlerFunc {
	return func(c *gin.Context) {
		c.Request = c.Request.WithContext(access.WithDocumentOperation(c.Request.Context(), operation))
		c.Next()
	}
}

func registerDocumentAccessRoutes(r *gin.RouterGroup, store *access.DocumentAccessStore) {
	if store == nil {
		return
	}
	group := r.Group("/document-access/groups")
	group.GET("", func(c *gin.Context) {
		data, err := store.Groups(c.Request.Context())
		writeDocumentSettings(c, data, err)
	})
	save := func(c *gin.Context) {
		var data access.DocumentGroupSettings
		if err := c.ShouldBindJSON(&data); err != nil {
			writeDocumentSettings(c, nil, access.ErrInvalidDocumentAccess)
			return
		}
		result, err := store.SaveGroup(c.Request.Context(), c.Param("id"), data)
		writeDocumentSettings(c, result, err)
	}
	group.POST("", save)
	group.PUT("/:id", save)
	group.DELETE("/:id", func(c *gin.Context) {
		writeDocumentSettings(c, nil, store.DeleteGroup(c.Request.Context(), c.Param("id")))
	})

	r.GET("/knowledge-bases/:id/document-access", func(c *gin.Context) {
		result, err := store.LibrarySettings(c.Request.Context(), c.Param("id"))
		writeDocumentSettings(c, result, err)
	})
	r.PUT("/knowledge-bases/:id/document-access", func(c *gin.Context) {
		var data access.DocumentLibraryUpdate
		if err := c.ShouldBindJSON(&data); err != nil {
			writeDocumentSettings(c, nil, access.ErrInvalidDocumentAccess)
			return
		}
		ctx, id := c.Request.Context(), c.Param("id")
		if err := store.SaveLibrary(ctx, id, data); err != nil {
			writeDocumentSettings(c, nil, err)
			return
		}
		if data.State == access.DocumentPolicyPreparing {
			result, err := store.CheckLibraryLinks(ctx, id)
			writeDocumentSettings(c, result, err)
			return
		}
		result, err := store.LibrarySettings(ctx, id)
		writeDocumentSettings(c, result, err)
	})
	r.POST("/knowledge-bases/:id/document-access/check", func(c *gin.Context) {
		result, err := store.CheckLibraryLinks(c.Request.Context(), c.Param("id"))
		writeDocumentSettings(c, result, err)
	})
}

func writeDocumentSettings(c *gin.Context, data any, err error) {
	switch {
	case err == nil:
		c.JSON(http.StatusOK, gin.H{"success": true, "data": data})
	case errors.Is(err, access.ErrForbidden):
		c.JSON(http.StatusForbidden, gin.H{"error": "Workspace administrator required"})
	case errors.Is(err, access.ErrNotFound):
		c.JSON(http.StatusNotFound, gin.H{"error": "Resource not found"})
	case errors.Is(err, access.ErrDocumentAccessModeChanged):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
	case errors.Is(err, access.ErrDocumentLinksUnverified):
		c.JSON(http.StatusConflict, gin.H{"error": err.Error(), "code": "DOCUMENT_LINKS_UNVERIFIED"})
	case errors.Is(err, access.ErrInvalidDocumentAccess):
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
	default:
		logger.ErrorWithFields(c.Request.Context(), err, nil)
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Could not save or read document access settings"})
	}
}
