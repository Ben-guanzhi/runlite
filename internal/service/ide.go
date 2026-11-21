package service

// IDE 门面：把 internal/ide 的语义快照接到项目注册表上。客户端只传项目 key，
// 路径解析、缓存与变更列表存储都在这里完成。

import (
	"path/filepath"

	"runlite/internal/git"
	"runlite/internal/ide"
	"runlite/internal/project"
)

func (s *Service) ideProject(key string) (*project.Project, string, error) {
	p, err := s.reg.Resolve(key)
	if err != nil {
		return nil, "", err
	}
	return p, filepath.FromSlash(p.Dir), nil
}

// IDEModel 返回 Spring 语义快照（端点、Bean、配置属性、配置键、依赖）。
func (s *Service) IDEModel(key string) (*ide.Model, error) {
	_, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	return s.ide.Model(dir)
}

func (s *Service) IDECheck(key string) ([]ide.Check, error) {
	_, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	return s.ide.Check(dir)
}

func (s *Service) IDEComplete(key string, req ide.CompletionRequest) ([]ide.CompletionItem, error) {
	_, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	return s.ide.Complete(dir, req)
}

func (s *Service) IDESymbols(key, q string) ([]ide.Location, error) {
	_, dir, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	m, err := s.ide.Model(dir)
	if err != nil {
		return nil, err
	}
	return m.Symbols(q), nil
}

// Changelists 返回项目的变更列表；默认列表一定存在。
func (s *Service) Changelists(key string) ([]ide.Changelist, error) {
	p, _, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	return s.changelists.Load(p.ID)
}

// ChangelistAction 执行 create / delete / rename / assign，返回最新列表。
func (s *Service) ChangelistAction(key, action, name, newName string, paths []string) ([]ide.Changelist, error) {
	p, _, err := s.ideProject(key)
	if err != nil {
		return nil, err
	}
	lists, err := s.changelists.Load(p.ID)
	if err != nil {
		return nil, err
	}
	lists, err = ide.ApplyChangelist(lists, action, name, paths, newName)
	if err != nil {
		return nil, err
	}
	if err := s.changelists.Save(p.ID, lists); err != nil {
		return nil, err
	}
	return lists, nil
}

// GitGraph 返回提交图（IDEA Log 的分支线）。
func (s *Service) GitGraph(key string, limit int) ([]git.GraphNode, error) {
	dir, err := s.gitDirOf(key)
	if err != nil {
		return nil, err
	}
	return git.Graph(dir, limit)
}
