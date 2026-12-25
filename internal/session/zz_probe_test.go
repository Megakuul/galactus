package session
import ("testing";"time";"errors";"github.com/megakuul/galactus/internal/core")
func TestZZProbe(t *testing.T){
 size := &core.WorkSize{Head:"c1",Files:1,Lines:100}; since := map[string]int{}
 h := workHarness(t,size,since); s := h.rested("say:hello")
 h.brief(s.ID, fullBrief,false)
 check := func(a string, f error){ time.Sleep(2*time.Millisecond); c,err:=h.m.PrepareCheck(ctx,s.ID); if err!=nil{t.Log("prepare",err);return}; if _,err:=h.m.CheckDone(ctx,s.ID,c,a,f);err!=nil{t.Fatal(err)}; h.waitState(s.ID,core.SessionIdle)}
 check("Verdict: pass",nil)
 // more work under the same brief
 size.Head="c2"; since["c1"]=60
 h.send(s.ID,"say:more"); h.waitEvent(s.ID,0,core.EventAssistant,"more"); h.waitState(s.ID,core.SessionIdle)
 h.brief(s.ID,core.Brief{},true)
 for i:=0;i<3;i++{ check("",errors.New("usage limit")); t.Log("FAILED: ",h.m.MayDeliver(ctx,s.ID,"account at limit")) }
 for i:=0;i<3;i++{ check("wrong objection\nVerdict: fix",nil); t.Log("OBJECTS: ",h.m.MayDeliver(ctx,s.ID,"checker wrong")) }
 since["c1"]=20
 t.Log("OBJECTED, 20 lines since: ",h.m.MayDeliver(ctx,s.ID,""))
 since["c1"]=60
 h.brief(s.ID, fullBrief,false)
 check("real new objection\nVerdict: fix",nil)
 t.Log("new brief, one objection, despite: ",h.m.MayDeliver(ctx,s.ID,"x"))
}
