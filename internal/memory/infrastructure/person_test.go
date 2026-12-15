package infrastructure

import "testing"

func TestSelectPersonStage(t *testing.T) {
	rows := []personRow{
		{Category: "游戏：GTNH：游戏阶段", Value: "MV", Body: "我现在在MV", Stage: true, Source: 4},
		{Category: "游戏：GTNH：游戏阶段", Value: "LV", Body: "我在LV", Stage: true, Source: 3},
		{Category: "游戏：GTNH：供电", Value: "小发电机", Body: "用小发电机", Stage: true, Source: 2},
		{Category: "游戏：另一存档：游戏阶段", Value: "EV", Body: "我在EV", Stage: true, Source: 1},
	}
	if values, ambiguous := selectPerson(rows, "游戏玩到什么阶段了", "game"); !ambiguous || len(values) != 0 {
		t.Fatal(values, ambiguous)
	}
	values, ambiguous := selectPerson(rows, "GTNH 玩到什么阶段了", "game")
	if ambiguous || len(values) != 1 || values[0].Source != 4 {
		t.Fatal(values, ambiguous)
	}
	if values, _ := selectPerson(rows, "家里吃什么", "food"); len(values) > 0 {
		t.Fatal(values)
	}
}
