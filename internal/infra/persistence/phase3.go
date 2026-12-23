package persistence

import (
	"context"

	"github.com/kubeforge/k8s-dev-agent/internal/domain"
)

// --- KnowledgeRepository ---

func (s *Store) CreateKnowledgeDoc(ctx context.Context, d *domain.KnowledgeDoc) error {
	m := KnowledgeDocModel{
		ID:              d.ID,
		Title:           d.Title,
		Category:        d.Category,
		Tags:            d.Tags,
		Content:         d.Content,
		SymptomPatterns: d.SymptomPatterns,
		Scope:           d.Scope,
		ExclusionRules:  d.ExclusionRules,
		EmbeddingJSON:   d.EmbeddingJSON,
		CreatedAt:       d.CreatedAt,
		UpdatedAt:       d.UpdatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) ListKnowledgeDocs(ctx context.Context) ([]*domain.KnowledgeDoc, error) {
	var models []KnowledgeDocModel
	if err := s.db.WithContext(ctx).Order("created_at desc").Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.KnowledgeDoc, 0, len(models))
	for i := range models {
		out = append(out, &domain.KnowledgeDoc{
			ID:              models[i].ID,
			Title:           models[i].Title,
			Category:        models[i].Category,
			Tags:            models[i].Tags,
			Content:         models[i].Content,
			SymptomPatterns: models[i].SymptomPatterns,
			Scope:           models[i].Scope,
			ExclusionRules:  models[i].ExclusionRules,
			EmbeddingJSON:   models[i].EmbeddingJSON,
			CreatedAt:       models[i].CreatedAt,
			UpdatedAt:       models[i].UpdatedAt,
		})
	}
	return out, nil
}

func (s *Store) UpdateKnowledgeEmbedding(ctx context.Context, id, embeddingJSON string) error {
	return s.db.WithContext(ctx).Model(&KnowledgeDocModel{}).
		Where("id = ?", id).
		Update("embedding_json", embeddingJSON).Error
}

func (s *Store) DeleteKnowledgeDoc(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&KnowledgeDocModel{}, "id = ?", id).Error
}

type KnowledgeRepo struct{ *Store }

func (r KnowledgeRepo) Create(ctx context.Context, d *domain.KnowledgeDoc) error {
	return r.CreateKnowledgeDoc(ctx, d)
}
func (r KnowledgeRepo) List(ctx context.Context) ([]*domain.KnowledgeDoc, error) {
	return r.ListKnowledgeDocs(ctx)
}
func (r KnowledgeRepo) UpdateEmbedding(ctx context.Context, id, embeddingJSON string) error {
	return r.UpdateKnowledgeEmbedding(ctx, id, embeddingJSON)
}
func (r KnowledgeRepo) Delete(ctx context.Context, id string) error {
	return r.DeleteKnowledgeDoc(ctx, id)
}

// --- PolicyRepository ---

func (s *Store) CreatePolicyRule(ctx context.Context, p *domain.PolicyRule) error {
	m := PolicyRuleModel{
		ID:          p.ID,
		Name:        p.Name,
		RuleType:    p.RuleType,
		Severity:    p.Severity,
		ConfigValue: p.ConfigValue,
		Description: p.Description,
		Enabled:     p.Enabled,
		CreatedAt:   p.CreatedAt,
		UpdatedAt:   p.UpdatedAt,
	}
	return s.db.WithContext(ctx).Create(&m).Error
}

func (s *Store) ListPolicyRules(ctx context.Context, onlyEnabled bool) ([]*domain.PolicyRule, error) {
	var models []PolicyRuleModel
	q := s.db.WithContext(ctx).Order("created_at asc")
	if onlyEnabled {
		q = q.Where("enabled = ?", true)
	}
	if err := q.Find(&models).Error; err != nil {
		return nil, err
	}
	out := make([]*domain.PolicyRule, 0, len(models))
	for i := range models {
		out = append(out, &domain.PolicyRule{
			ID:          models[i].ID,
			Name:        models[i].Name,
			RuleType:    models[i].RuleType,
			Severity:    models[i].Severity,
			ConfigValue: models[i].ConfigValue,
			Description: models[i].Description,
			Enabled:     models[i].Enabled,
			CreatedAt:   models[i].CreatedAt,
			UpdatedAt:   models[i].UpdatedAt,
		})
	}
	return out, nil
}

func (s *Store) UpdatePolicyRule(ctx context.Context, p *domain.PolicyRule) error {
	return s.db.WithContext(ctx).Model(&PolicyRuleModel{}).Where("id = ?", p.ID).Updates(map[string]any{
		"name":         p.Name,
		"rule_type":    p.RuleType,
		"severity":     p.Severity,
		"config_value": p.ConfigValue,
		"description":  p.Description,
		"enabled":      p.Enabled,
		"updated_at":   p.UpdatedAt,
	}).Error
}

func (s *Store) DeletePolicyRule(ctx context.Context, id string) error {
	return s.db.WithContext(ctx).Delete(&PolicyRuleModel{}, "id = ?", id).Error
}

type PolicyRepo struct{ *Store }

func (r PolicyRepo) Create(ctx context.Context, p *domain.PolicyRule) error {
	return r.CreatePolicyRule(ctx, p)
}
func (r PolicyRepo) List(ctx context.Context) ([]*domain.PolicyRule, error) {
	return r.ListPolicyRules(ctx, false)
}
func (r PolicyRepo) ListEnabled(ctx context.Context) ([]*domain.PolicyRule, error) {
	return r.ListPolicyRules(ctx, true)
}
func (r PolicyRepo) Update(ctx context.Context, p *domain.PolicyRule) error {
	return r.UpdatePolicyRule(ctx, p)
}
func (r PolicyRepo) Delete(ctx context.Context, id string) error {
	return r.DeletePolicyRule(ctx, id)
}
