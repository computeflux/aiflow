package service

import (
	"strings"
	"time"

	"github.com/computeflux/auth/model"
	"gorm.io/gorm"
)

// AIBotAccountSvc AI 机器人渠道账号管理（渠道原生账号，不关联 auth_users）。
type AIBotAccountSvc struct {
	db *gorm.DB
}

func NewAIBotAccountSvc(db *gorm.DB) *AIBotAccountSvc {
	return &AIBotAccountSvc{db: db}
}

// CreateAIBotInput 新建 bot 账号入参；布尔字段用指针以区分「未传」与显式 false。
type CreateAIBotInput struct {
	Channel        string   `json:"channel"`
	PlatformUserID string   `json:"platform_user_id"`
	DisplayName    string   `json:"display_name"`
	Roles          []string `json:"roles"`
	CanView        *bool    `json:"can_view"`
	CanWrite       *bool    `json:"can_write"`
	Enabled        *bool    `json:"enabled"`
}

// UpdateAIBotInput 更新入参（全部可选，partial update）。
type UpdateAIBotInput struct {
	Channel        *string   `json:"channel"`
	PlatformUserID *string   `json:"platform_user_id"`
	DisplayName    *string   `json:"display_name"`
	Roles          *[]string `json:"roles"`
	CanView        *bool     `json:"can_view"`
	CanWrite       *bool     `json:"can_write"`
	Enabled        *bool     `json:"enabled"`
}

// BotAccountView 对外 DTO（service 层不依赖 gin）。
type BotAccountView struct {
	ID             string    `json:"id"`
	Channel        string    `json:"channel"`
	PlatformUserID string    `json:"platform_user_id"`
	DisplayName    string    `json:"display_name"`
	Subject        string    `json:"subject"`
	Roles          []string  `json:"roles"`
	CanView        bool      `json:"can_view"`
	CanWrite       bool      `json:"can_write"`
	Enabled        bool      `json:"enabled"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

// View 把数据模型转成对外 DTO。
func View(a *model.AIBotAccount) BotAccountView {
	return BotAccountView{
		ID:             a.ID,
		Channel:        a.Channel,
		PlatformUserID: a.PlatformUserID,
		DisplayName:    a.DisplayName,
		Subject:        a.Subject,
		Roles:          ParseRoles(a.RolesCSV),
		CanView:        a.CanView,
		CanWrite:       a.CanWrite,
		Enabled:        a.Enabled,
		CreatedAt:      a.CreatedAt,
		UpdatedAt:      a.UpdatedAt,
	}
}

// List 列表：channel 精确过滤（小写）、q 模糊匹配平台账号/昵称/subject。
func (s *AIBotAccountSvc) List(channel, q string) ([]model.AIBotAccount, error) {
	query := s.db.Model(&model.AIBotAccount{})
	if ch := normalizeChannel(channel); ch != "" {
		query = query.Where("channel = ?", ch)
	}
	if kw := strings.TrimSpace(q); kw != "" {
		like := "%" + kw + "%"
		query = query.Where("platform_user_id LIKE ? OR display_name LIKE ? OR subject LIKE ?", like, like, like)
	}
	var out []model.AIBotAccount
	err := query.Order("updated_at DESC, id DESC").Find(&out).Error
	return out, err
}

// Create 新建 bot 账号；重复 (channel, platform_user_id) 返回 409。
func (s *AIBotAccountSvc) Create(in CreateAIBotInput) (*model.AIBotAccount, error) {
	channel := normalizeChannel(in.Channel)
	if channel == "" {
		return nil, model.NewErr(400, "channel required")
	}
	pid := normalizePlatformUserID(channel, in.PlatformUserID)
	if pid == "" {
		return nil, model.NewErr(400, "platform_user_id required")
	}

	canView := true
	if in.CanView != nil {
		canView = *in.CanView
	}
	canWrite := false
	if in.CanWrite != nil {
		canWrite = *in.CanWrite
	}
	enabled := true
	if in.Enabled != nil {
		enabled = *in.Enabled
	}

	acc := &model.AIBotAccount{
		ID:             newULID(),
		Channel:        channel,
		PlatformUserID: pid,
		DisplayName:    strings.TrimSpace(in.DisplayName),
		Subject:        defaultBotSubject(channel, pid),
		RolesCSV:       JoinRoles(in.Roles),
		CanView:        canView,
		CanWrite:       canWrite,
		Enabled:        enabled,
	}
	if err := s.db.Create(acc).Error; err != nil {
		if isDuplicateErr(err) {
			return nil, model.NewErr(409, "该渠道账号已存在")
		}
		return nil, err
	}
	return acc, nil
}

// Update 更新 bot 账号（partial）；缺记录返回 gorm.ErrRecordNotFound。
// channel/platform_user_id 变更时重新归一化并重算 Subject。
func (s *AIBotAccountSvc) Update(id string, in UpdateAIBotInput) (*model.AIBotAccount, error) {
	var acc model.AIBotAccount
	if err := s.db.First(&acc, "id = ?", id).Error; err != nil {
		return nil, err
	}

	channel := acc.Channel
	pid := acc.PlatformUserID
	identityChanged := false
	if in.Channel != nil {
		if ch := normalizeChannel(*in.Channel); ch != "" && ch != channel {
			channel = ch
			identityChanged = true
		}
	}
	if in.PlatformUserID != nil {
		if p := normalizePlatformUserID(channel, *in.PlatformUserID); p != "" && p != pid {
			pid = p
			identityChanged = true
		}
	}
	if identityChanged {
		acc.Channel = channel
		acc.PlatformUserID = pid
		acc.Subject = defaultBotSubject(channel, pid)
	}

	if in.DisplayName != nil {
		acc.DisplayName = strings.TrimSpace(*in.DisplayName)
	}
	if in.Roles != nil {
		acc.RolesCSV = JoinRoles(*in.Roles)
	}
	if in.CanView != nil {
		acc.CanView = *in.CanView
	}
	if in.CanWrite != nil {
		acc.CanWrite = *in.CanWrite
	}
	if in.Enabled != nil {
		acc.Enabled = *in.Enabled
	}

	if err := s.db.Save(&acc).Error; err != nil {
		if isDuplicateErr(err) {
			return nil, model.NewErr(409, "该渠道账号已存在")
		}
		return nil, err
	}
	return &acc, nil
}

// Delete 删除 bot 账号；缺记录返回 gorm.ErrRecordNotFound。
func (s *AIBotAccountSvc) Delete(id string) error {
	res := s.db.Where("id = ?", id).Delete(&model.AIBotAccount{})
	if res.Error != nil {
		return res.Error
	}
	if res.RowsAffected == 0 {
		return gorm.ErrRecordNotFound
	}
	return nil
}

// Resolve 按 (channel, platform_user_id) 查找启用中的 bot 账号。
func (s *AIBotAccountSvc) Resolve(channel, platformUserID string) (*model.AIBotAccount, error) {
	ch := normalizeChannel(channel)
	pid := normalizePlatformUserID(ch, platformUserID)
	if ch == "" || pid == "" {
		return nil, gorm.ErrRecordNotFound
	}
	var acc model.AIBotAccount
	if err := s.db.Where("channel = ? AND platform_user_id = ? AND enabled = ?", ch, pid, true).
		First(&acc).Error; err != nil {
		return nil, err
	}
	return &acc, nil
}

// ParseRoles 解析逗号分隔角色：去空格、去重、丢弃空项。
func ParseRoles(csv string) []string {
	return normalizeRoles(strings.Split(csv, ","))
}

// JoinRoles 把角色列表拼成逗号分隔串（去空格、去重、丢弃空项）。
func JoinRoles(roles []string) string {
	return strings.Join(normalizeRoles(roles), ",")
}

// normalizeChannel 归一化渠道名：去空格 + 小写。
func normalizeChannel(channel string) string {
	return strings.ToLower(strings.TrimSpace(channel))
}

// normalizePlatformUserID 去空格并剥离首部 "<channel>:" 前缀（telegram:123 -> 123）。
func normalizePlatformUserID(channel, platformUserID string) string {
	pid := strings.TrimSpace(platformUserID)
	if channel == "" {
		return pid
	}
	prefix := channel + ":"
	if len(pid) > len(prefix) && strings.EqualFold(pid[:len(prefix)], prefix) {
		pid = strings.TrimSpace(pid[len(prefix):])
	}
	return pid
}

// defaultBotSubject bot token 的默认 subject。
func defaultBotSubject(channel, platformUserID string) string {
	return "bot:" + channel + ":" + platformUserID
}

func normalizeRoles(roles []string) []string {
	out := make([]string, 0, len(roles))
	seen := make(map[string]bool, len(roles))
	for _, raw := range roles {
		r := strings.TrimSpace(raw)
		if r == "" || seen[r] {
			continue
		}
		seen[r] = true
		out = append(out, r)
	}
	return out
}

func isDuplicateErr(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "duplicate") || strings.Contains(msg, "1062")
}
