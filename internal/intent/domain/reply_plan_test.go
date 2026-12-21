package domain

import "testing"

func TestResourceEligibilityDoesNotOverrideSpecificPlans(t *testing.T) {
	for name, change := range map[string]func(*ReplyPlan){
		"optional":  func(p *ReplyPlan) { p.Participation = ParticipationOptional },
		"ambiguous": func(p *ReplyPlan) { p.SubjectResolution = SubjectAmbiguous },
		"subject":   func(p *ReplyPlan) { p.MemorySubjects = []MemorySubject{{UserID: 42}} },
		"history":   func(p *ReplyPlan) { p.InformationNeeds = append(p.InformationNeeds, "history") },
		"personal":  func(p *ReplyPlan) { p.InformationNeeds = append(p.InformationNeeds, "personal_memory") },
		"explicit":  func(p *ReplyPlan) { p.CapabilityNeeds = []string{"tool"} },
		"clarify":   func(p *ReplyPlan) { p.ReplyStyle = ReplyStyleClarify },
		"social":    func(p *ReplyPlan) { p.Action = "direct_social" },
	} {
		t.Run(name, func(t *testing.T) {
			p := PlanReply(DecisionReply, nil)
			p.InformationNeeds = []string{"task_context"}
			change(p)
			if p.MayRequestResources() {
				t.Fatal("specific plan unexpectedly opened general read tools")
			}
		})
	}
}
