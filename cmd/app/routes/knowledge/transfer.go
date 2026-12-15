package knowledge

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"

	"github.com/HappyLadySauceM/Nagi/cmd/app/middleware"
	"github.com/HappyLadySauceM/Nagi/cmd/app/types/common"
	memory "github.com/HappyLadySauceM/Nagi/internal/memory/application"
)

func (h *Handler) transfer(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	actor := middleware.ActorFrom(r.Context())
	if actor != "admin" && actor != "local" {
		common.WriteFailure(w, 403, "仅管理员可迁移记忆")
		return
	}
	if h.svcCtx.Memory == nil || h.svcCtx.Accounts == nil {
		common.WriteFailure(w, 503, "记忆服务不可用")
		return
	}
	bot, err := strconv.ParseInt(r.URL.Query().Get("bot_id"), 10, 64)
	_, known := h.svcCtx.Accounts.Lookup(bot)
	for _, account := range h.svcCtx.Accounts.List() {
		known = known || account.OwnsBotID(bot)
	}
	if err != nil || bot <= 0 || !known {
		common.WriteFailure(w, 400, "请选择已配置的机器人")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 12*time.Second)
	defer cancel()
	var result any
	switch r.PathValue("action") {
	case "export":
		result, err = h.svcCtx.Memory.ExportKnowledge(ctx, bot)
	case "preview", "import":
		var file memory.TransferFile
		decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 17<<20))
		decoder.DisallowUnknownFields()
		if decoder.Decode(&file) != nil || decoder.Decode(new(any)) != io.EOF {
			common.WriteFailure(w, 400, "迁移文件格式或大小不正确")
			return
		}
		result, err = h.svcCtx.Memory.ImportKnowledge(ctx, bot, file, r.PathValue("action") == "import")
	default:
		common.WriteFailure(w, 404, "未知操作")
		return
	}
	if errors.Is(err, memory.ErrMemoryInvalid) {
		common.WriteFailure(w, 400, "请检查文件版本、大小、完整性和机器人 QQ 号")
		return
	}
	if err != nil {
		common.WriteFailure(w, 500, "迁移失败，请核对来源和目标库后重试")
		return
	}
	common.WriteSuccess(w, result)
}
