package service

import (
	"errors"
	"testing"

	"runlite/internal/config"
	"runlite/internal/project"
)

// 乐观并发：写方必须带着自己读到的代数回来。代数对不上就拒绝，配置不许被覆盖。
func TestSetProfileRejectsStaleRevision(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	if p.Revision != 1 {
		t.Fatalf("新建项目的代数 = %d，想要 1", p.Revision)
	}

	got, err := svc.SetProfile(p.ID, "dev", p.Revision)
	if err != nil {
		t.Fatalf("用当前代数改 profile: %v", err)
	}
	if got != 2 {
		t.Fatalf("改完后的代数 = %d，想要 2", got)
	}

	// 用过期代数再改：必须冲突，而且 profile 保持 dev。
	_, err = svc.SetProfile(p.ID, "prod", 1)
	var rc *project.RevisionConflict
	if !errors.As(err, &rc) {
		t.Fatalf("过期代数应返回 RevisionConflict，实得 %v", err)
	}
	cur, _ := svc.Resolve(p.ID)
	cfg, _ := cur.ActiveConfig()
	if cfg.Profile != "dev" {
		t.Fatalf("冲突后 profile 被覆盖成 %q，想要 dev", cfg.Profile)
	}

	// 传 0 = 不检查（兼容老客户端/脚本）：仍能改，但代数照常前进。
	got, err = svc.SetProfile(p.ID, "prod", 0)
	if err != nil {
		t.Fatalf("代数 0 应跳过检查: %v", err)
	}
	if got != 3 {
		t.Fatalf("跳过检查后代数 = %d，想要 3", got)
	}
}

// Resolve 必须给副本：读方改了它不能污染注册表里的真相。
func TestResolveReturnsCopy(t *testing.T) {
	svc, err := New(config.For(t.TempDir()))
	if err != nil {
		t.Fatalf("service.New: %v", err)
	}
	p, err := svc.Add(AddRequest{Dir: t.TempDir(), Cmd: "ping -n 60 127.0.0.1"})
	if err != nil {
		t.Fatalf("add: %v", err)
	}
	a, err := svc.Resolve(p.ID)
	if err != nil {
		t.Fatalf("resolve: %v", err)
	}
	a.Name = "被篡改的名字"
	a.Configs[0].Profile = "被篡改的 profile"
	a.Configs[0].Args = append(a.Configs[0].Args, "被篡改的参数")

	b, err := svc.Resolve(p.ID)
	if err != nil {
		t.Fatalf("resolve again: %v", err)
	}
	if b.Name != p.Name {
		t.Fatalf("副本被写回注册表：Name = %q", b.Name)
	}
	if b.Configs[0].Profile != "" || len(b.Configs[0].Args) != 0 {
		t.Fatalf("副本被写回注册表：cfg = %+v", b.Configs[0])
	}
}
