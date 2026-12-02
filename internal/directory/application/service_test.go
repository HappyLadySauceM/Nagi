// Tests for directory sync mapping and account isolation.
// 目录同步映射与账号隔离的测试。
package application

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"testing"
	"time"

	domain "github.com/HappyLadySauceM/Nagi/internal/directory/domain"
	obcontracts "github.com/HappyLadySauceM/Nagi/internal/onebot/contracts"
	obdomain "github.com/HappyLadySauceM/Nagi/internal/onebot/domain"
	"github.com/HappyLadySauceM/Nagi/internal/testsupport"
)

// testLogger discards log output.
// testLogger 丢弃日志输出。
func testLogger() *slog.Logger {
	return slog.New(slog.NewTextHandler(io.Discard, nil))
}

// fakeInfo satisfies InfoReader by embedding the interface and overriding used methods.
// fakeInfo 内嵌 InfoReader 接口并重写用到的方法。
type fakeInfo struct {
	obcontracts.InfoReader
	login       obdomain.LoginInfo
	friends     []obdomain.FriendInfo
	groups      []obdomain.GroupInfo
	members     []obdomain.GroupMemberInfo
	member      obdomain.GroupMemberInfo
	memberQuery func(obdomain.GroupID, obdomain.UserID, bool) (obdomain.GroupMemberInfo, error)
	group       obdomain.GroupInfo
}

func (f *fakeInfo) GetLoginInfo(context.Context) (obdomain.LoginInfo, error) { return f.login, nil }
func (f *fakeInfo) GetFriendList(context.Context) ([]obdomain.FriendInfo, error) {
	return f.friends, nil
}
func (f *fakeInfo) GetGroupList(context.Context, bool) ([]obdomain.GroupInfo, error) {
	return f.groups, nil
}
func (f *fakeInfo) GetGroupMemberList(context.Context, obdomain.GroupID) ([]obdomain.GroupMemberInfo, error) {
	return f.members, nil
}
func (f *fakeInfo) GetGroupMemberInfo(_ context.Context, group obdomain.GroupID, user obdomain.UserID, noCache bool) (obdomain.GroupMemberInfo, error) {
	if f.memberQuery != nil {
		return f.memberQuery(group, user, noCache)
	}
	return f.member, nil
}
func (f *fakeInfo) GetGroupInfo(context.Context, obdomain.GroupID, bool) (obdomain.GroupInfo, error) {
	return f.group, nil
}

// fakeInfos resolves one reader per account.
// fakeInfos 按账号解析对应的查询能力。
type fakeInfos map[int64]obcontracts.InfoReader

func (f fakeInfos) InfoReader(botID int64) (obcontracts.InfoReader, bool) {
	reader, ok := f[botID]
	return reader, ok
}

func newTestService(info fakeInfos, repo *testsupport.DirectoryRepo) *Service {
	svc, err := NewService(repo, info, testLogger())
	if err != nil {
		panic(err)
	}
	return svc
}

// TestSyncUpsertsAccountContactsAndGroups verifies that Sync maps OneBot results
// into repository upserts with correct values and counts.
// TestSyncUpsertsAccountContactsAndGroups 验证 Sync 将 OneBot 结果正确映射为
// 仓库 upsert 的值与数量。
func TestSyncUpsertsAccountContactsAndGroups(t *testing.T) {
	info := &fakeInfo{
		login:   obdomain.LoginInfo{UserID: 10000, Nickname: "小雪"},
		friends: []obdomain.FriendInfo{{UserID: 1, Nickname: "甲", Remark: "备注甲"}, {UserID: 2, Nickname: "乙"}},
		groups:  []obdomain.GroupInfo{{GroupID: 7, GroupName: "测试群", MemberCount: 3}},
	}
	repo := testsupport.NewDirectoryRepo()
	svc := newTestService(fakeInfos{10000: info}, repo)

	result, err := svc.Sync(context.Background(), 10000)
	if err != nil {
		t.Fatalf("sync: %v", err)
	}
	if result.BotID != 10000 || result.Contacts != 2 || result.Groups != 1 {
		t.Fatalf("sync result = %+v", result)
	}
	if repo.Accounts[10000] == "" {
		t.Fatalf("bot account row missing: %+v", repo.Accounts)
	}
	contacts := repo.Contacts[10000]
	if len(contacts) != 2 || contacts[0].Remark != "备注甲" || contacts[1].UserID != 2 {
		t.Fatalf("contacts = %+v", contacts)
	}
	groups := repo.Groups[10000]
	if len(groups) != 1 || groups[0].GroupID != 7 || groups[0].MemberCount != 3 {
		t.Fatalf("groups = %+v", groups)
	}
}

// TestSyncRejectsEndpointServingAnotherAccount verifies that a mismatched
// login identity never writes rows under the requested account.
// TestSyncRejectsEndpointServingAnotherAccount 验证登录身份不一致时不会给请求账号写数据。
func TestSyncRejectsEndpointServingAnotherAccount(t *testing.T) {
	info := &fakeInfo{login: obdomain.LoginInfo{UserID: 20000}}
	repo := testsupport.NewDirectoryRepo()
	svc := newTestService(fakeInfos{10000: info}, repo)

	if _, err := svc.Sync(context.Background(), 10000); err == nil {
		t.Fatal("expected identity mismatch error")
	}
	if len(repo.Contacts) != 0 || len(repo.Groups) != 0 {
		t.Fatalf("mismatched endpoint must not write rows: %+v", repo)
	}
}

// TestSyncWithoutConnectionReportsOffline verifies the account must be connected.
// TestSyncWithoutConnectionReportsOffline 验证账号必须在线。
func TestSyncWithoutConnectionReportsOffline(t *testing.T) {
	if _, err := newTestService(fakeInfos{}, testsupport.NewDirectoryRepo()).Sync(context.Background(), 10000); !errors.Is(err, ErrAccountOffline) {
		t.Fatalf("expected offline error, got %v", err)
	}
}

// TestSyncGroupMembersRequiresSyncedAccount verifies that member sync fails with a
// clear error before any account sync happened.
// TestSyncGroupMembersRequiresSyncedAccount 验证未同步账号前成员同步返回明确错误。
func TestSyncGroupMembersRequiresSyncedAccount(t *testing.T) {
	svc := newTestService(fakeInfos{10000: &fakeInfo{}}, testsupport.NewDirectoryRepo())
	_, err := svc.SyncGroupMembers(context.Background(), 10000, 7)
	if !errors.Is(err, ErrBotNotSynced) {
		t.Fatalf("expected not-synced error, got %v", err)
	}
}

// TestSyncGroupMembersUpsertsMembers verifies the member mapping after a sync.
// TestSyncGroupMembersUpsertsMembers 验证账号同步后的成员映射。
func TestSyncGroupMembersUpsertsMembers(t *testing.T) {
	info := &fakeInfo{
		login:   obdomain.LoginInfo{UserID: 10000},
		members: []obdomain.GroupMemberInfo{{UserID: 5, Nickname: "丙", Card: "管理", Role: obdomain.MemberRole("admin")}},
	}
	repo := testsupport.NewDirectoryRepo()
	svc := newTestService(fakeInfos{10000: info}, repo)
	if _, err := svc.Sync(context.Background(), 10000); err != nil {
		t.Fatalf("sync: %v", err)
	}
	if _, err := svc.SyncGroupMembers(context.Background(), 10000, 7); err != nil {
		t.Fatalf("sync members: %v", err)
	}
	members := repo.Members[7]
	if len(members) != 1 || members[0].UserID != 5 || members[0].Role != "admin" {
		t.Fatalf("members = %+v", members)
	}
}

// TestContactsScopesQueryToAccount verifies listings forward the account id.
// TestContactsScopesQueryToAccount 验证列表查询会把账号传给仓库。
func TestContactsScopesQueryToAccount(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	svc := newTestService(fakeInfos{}, repo)
	if _, err := svc.Contacts(context.Background(), 30000, domain.PageQuery{Page: 1}); err != nil {
		t.Fatalf("contacts: %v", err)
	}
	if repo.PageBot != 30000 {
		t.Fatalf("page bot id = %d, want 30000", repo.PageBot)
	}
}

// TestApplyMemberJoinUpsertsOneMember verifies a join notice writes exactly the
// joined member and refreshes the group member count.
// TestApplyMemberJoinUpsertsOneMember 验证入群通知只写入该成员并刷新群成员数。
func TestApplyMemberJoinUpsertsOneMember(t *testing.T) {
	info := &fakeInfo{
		login:  obdomain.LoginInfo{UserID: 10000},
		member: obdomain.GroupMemberInfo{UserID: 42, Nickname: "新人", Card: "新同学", Role: "member"},
		group:  obdomain.GroupInfo{GroupID: 7, GroupName: "测试群", MemberCount: 4},
	}
	repo := testsupport.NewDirectoryRepo()
	repo.Accounts[10000] = "fixture"
	svc := newTestService(fakeInfos{10000: info}, repo)
	if err := svc.ApplyMemberJoin(context.Background(), 10000, 7, 42); err != nil {
		t.Fatalf("apply join: %v", err)
	}
	members := repo.Members[7]
	if len(members) != 1 || members[0].UserID != 42 || members[0].Card != "新同学" {
		t.Fatalf("members = %+v", members)
	}
	groups := repo.Groups[10000]
	if len(groups) != 1 || groups[0].MemberCount != 4 {
		t.Fatalf("groups = %+v", groups)
	}
}

// TestApplyMemberLeaveDeletesOneMember verifies a leave notice removes only the
// member that left.
// TestApplyMemberLeaveDeletesOneMember 验证退群通知只删除离开的成员。
func TestApplyMemberLeaveDeletesOneMember(t *testing.T) {
	info := &fakeInfo{login: obdomain.LoginInfo{UserID: 10000}}
	repo := testsupport.NewDirectoryRepo()
	repo.Members[7] = []domain.GroupMember{{GroupID: 7, UserID: 42}, {GroupID: 7, UserID: 43}}
	svc := newTestService(fakeInfos{10000: info}, repo)
	if err := svc.ApplyMemberLeave(context.Background(), 10000, 7, 42); err != nil {
		t.Fatalf("apply leave: %v", err)
	}
	members := repo.Members[7]
	if len(members) != 1 || members[0].UserID != 43 {
		t.Fatalf("members = %+v", members)
	}
}

// TestApplyBotLeftClearsGroup verifies the bot being removed wipes the group.
// TestApplyBotLeftClearsGroup 验证机器人被移出群时清空该群目录数据。
func TestApplyBotLeftClearsGroup(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	repo.Members[7] = []domain.GroupMember{{GroupID: 7, UserID: 42}}
	repo.Groups[10000] = []domain.Group{{GroupID: 7, Name: "测试群"}}
	svc := newTestService(fakeInfos{10000: &fakeInfo{}}, repo)
	if err := svc.ApplyBotLeft(context.Background(), 10000, 7); err != nil {
		t.Fatalf("apply bot left: %v", err)
	}
	if _, ok := repo.Members[7]; ok {
		t.Fatalf("members should be cleared: %+v", repo.Members)
	}
	if len(repo.Groups[10000]) != 0 {
		t.Fatalf("groups = %+v", repo.Groups[10000])
	}
}

// TestApplyMemberJoinWithoutConnectionReportsOffline verifies an offline account
// cannot apply membership notices.
// TestApplyMemberJoinWithoutConnectionReportsOffline 验证账号离线时不处理成员事件。
func TestApplyMemberJoinWithoutConnectionReportsOffline(t *testing.T) {
	svc := newTestService(fakeInfos{}, testsupport.NewDirectoryRepo())
	if err := svc.ApplyMemberJoin(context.Background(), 10000, 7, 42); !errors.Is(err, ErrAccountOffline) {
		t.Fatalf("expected offline error, got %v", err)
	}
}

// TestApplyMemberJoinRequiresSyncedAccount verifies a join notice cannot write
// member rows before the account row exists.
// TestApplyMemberJoinRequiresSyncedAccount 验证账号行不存在时入群通知不写成员行。
func TestApplyMemberJoinRequiresSyncedAccount(t *testing.T) {
	info := &fakeInfo{
		login:  obdomain.LoginInfo{UserID: 10000},
		member: obdomain.GroupMemberInfo{UserID: 42},
	}
	repo := testsupport.NewDirectoryRepo()
	svc := newTestService(fakeInfos{10000: info}, repo)
	if err := svc.ApplyMemberJoin(context.Background(), 10000, 7, 42); !errors.Is(err, ErrBotNotSynced) {
		t.Fatalf("expected not-synced error, got %v", err)
	}
	if len(repo.Members) != 0 {
		t.Fatalf("members must stay untouched: %+v", repo.Members)
	}
}

// TestApplyBotJoinedSyncsFullMemberList verifies the bot joining a group pulls
// every member and refreshes the group metadata.
// TestApplyBotJoinedSyncsFullMemberList 验证机器人入群后全量同步成员并刷新群信息。
func TestApplyBotJoinedSyncsFullMemberList(t *testing.T) {
	info := &fakeInfo{
		login:   obdomain.LoginInfo{UserID: 10000},
		members: []obdomain.GroupMemberInfo{{UserID: 42}, {UserID: 43}},
		group:   obdomain.GroupInfo{GroupID: 7, GroupName: "测试群", MemberCount: 2},
	}
	repo := testsupport.NewDirectoryRepo()
	repo.Accounts[10000] = "fixture"
	svc := newTestService(fakeInfos{10000: info}, repo)
	if err := svc.ApplyBotJoined(context.Background(), 10000, 7); err != nil {
		t.Fatalf("apply bot joined: %v", err)
	}
	if members := repo.Members[7]; len(members) != 2 {
		t.Fatalf("members = %+v", members)
	}
	if groups := repo.Groups[10000]; len(groups) != 1 || groups[0].MemberCount != 2 {
		t.Fatalf("groups = %+v", groups)
	}
}

// TestApplyMemberLeaveWorksWhileOffline verifies a leave notice still removes
// the row when the endpoint is gone.
// TestApplyMemberLeaveWorksWhileOffline 验证端点离线时退群通知仍能删除成员行。
func TestApplyMemberLeaveWorksWhileOffline(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	repo.Members[7] = []domain.GroupMember{{GroupID: 7, UserID: 42}}
	svc := newTestService(fakeInfos{}, repo)
	if err := svc.ApplyMemberLeave(context.Background(), 10000, 7, 42); err != nil {
		t.Fatalf("apply leave while offline: %v", err)
	}
	if len(repo.Members[7]) != 0 {
		t.Fatalf("member should be removed: %+v", repo.Members[7])
	}
}

// TestBotGroupRoleReturnsStoredRole verifies the save-time role lookup forwards
// the account-scoped member role.
// TestBotGroupRoleReturnsStoredRole 验证保存时角色查询返回按账号存储的成员角色。
func TestBotGroupRoleReturnsStoredRole(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	repo.Roles[700] = "admin"
	svc, err := NewService(repo, fakeInfos{}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	role, err := svc.BotGroupRole(context.Background(), 100, 700)
	if err != nil || role != "admin" {
		t.Fatalf("role = %q err = %v", role, err)
	}
}

// TestBotGroupRoleUsesLiveLookupAndCaches verifies a connected account answers
// with the current role and refreshes the cached member row.
// TestBotGroupRoleUsesLiveLookupAndCaches 验证在线账号返回实时角色并刷新缓存成员行。
func TestBotGroupRoleUsesLiveLookupAndCaches(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	repo.Accounts[100] = "fixture"
	info := &fakeInfo{member: obdomain.GroupMemberInfo{UserID: 100, Nickname: "机器人", Role: "admin"}}
	svc, err := NewService(repo, fakeInfos{100: info}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	role, err := svc.BotGroupRole(context.Background(), 100, 700)
	if err != nil || role != "admin" {
		t.Fatalf("role = %q err = %v", role, err)
	}
	if repo.Roles[700] != "admin" {
		t.Fatalf("cache not refreshed: %+v", repo.Roles)
	}
}

// TestBotGroupRoleFallsBackToCachedAdminOnly verifies an offline account can
// use a cached admin/owner row but a cached member row is reported as unknown.
// TestBotGroupRoleFallsBackToCachedAdminOnly 验证离线账号可使用缓存的 admin/owner 行，
// 但缓存仅为 member 时按未知角色报告。
func TestBotGroupRoleFallsBackToCachedAdminOnly(t *testing.T) {
	repo := testsupport.NewDirectoryRepo()
	svc, err := NewService(repo, fakeInfos{}, testLogger())
	if err != nil {
		t.Fatal(err)
	}
	repo.Roles[700] = "admin"
	if role, err := svc.BotGroupRole(context.Background(), 100, 700); err != nil || role != "admin" {
		t.Fatalf("cached admin = %q err = %v", role, err)
	}
	repo.Roles[701] = "member"
	if _, err := svc.BotGroupRole(context.Background(), 100, 701); !errors.Is(err, ErrRoleUnavailable) {
		t.Fatalf("cached member error = %v, want role unavailable", err)
	}
	if _, err := svc.BotGroupRole(context.Background(), 100, 702); !errors.Is(err, ErrRoleUnavailable) {
		t.Fatalf("missing row error = %v, want role unavailable", err)
	}
}

func TestBotGroupCardRefresh(t *testing.T) {
	const botID, groupID = 100, 700
	for _, tc := range []struct {
		name    string
		cached  *domain.GroupMember
		offline bool
		want    string
		queries int
	}{
		{name: "missing", want: "新名片", queries: 1},
		{name: "stale account nickname", cached: &domain.GroupMember{UserID: botID, Nickname: "账号昵称", LastSeenAt: time.Now().Add(-time.Hour)}, want: "新名片", queries: 1},
		{name: "fresh without card", cached: &domain.GroupMember{UserID: botID, Nickname: "账号昵称", LastSeenAt: time.Now()}, want: "账号昵称"},
		{name: "refresh failure", cached: &domain.GroupMember{UserID: botID, Card: "旧名片"}, offline: true, want: "旧名片", queries: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := testsupport.NewDirectoryRepo()
			if tc.cached != nil {
				repo.Members[groupID] = []domain.GroupMember{*tc.cached}
			}
			calls := 0
			info := &fakeInfo{memberQuery: func(group obdomain.GroupID, user obdomain.UserID, noCache bool) (obdomain.GroupMemberInfo, error) {
				calls++
				if group != groupID || user != botID || !noCache {
					t.Fatalf("wrong member lookup: group=%d user=%d noCache=%v", group, user, noCache)
				}
				if tc.offline {
					return obdomain.GroupMemberInfo{}, errors.New("offline")
				}
				return obdomain.GroupMemberInfo{GroupID: groupID, UserID: botID, Card: "新名片", Role: "member"}, nil
			}}
			svc := newTestService(fakeInfos{botID: info}, repo)
			if got, err := svc.BotGroupCard(context.Background(), botID, groupID); err != nil || got != tc.want || calls != tc.queries {
				t.Fatalf("nickname=%q err=%v lookups=%d, want nickname=%q lookups=%d", got, err, calls, tc.want, tc.queries)
			}
			if tc.want == "新名片" && repo.Members[groupID][0].Card != tc.want {
				t.Fatal("fresh card was not cached")
			}
		})
	}
}
