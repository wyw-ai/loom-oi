-- Discover a visually consistent destination from successful approaches.
-- Teaching input consists only of consecutive sample grids and confirmed
-- single-key transitions. No class names, positions, colors or key meanings.
local abs, max, floor = math.abs, math.max, math.floor
local function distance(a,b)
    local error = 0
    for i=1,4 do error = max(error, abs(a[i]-b[i])) end
    return error
end

-- Find the largest gap in the brightness histogram. Look for isolated
-- foreground tiles and pool their quadrants, independent of integer zoom.
local function detect(frame)
    local pixels, bins = frame.samples, {}
    for _,row in ipairs(pixels) do
        for _,v in ipairs(row) do bins[v] = true end
    end
    local last, gap, cut = nil,0,nil
    for v=0,255 do
        if bins[v] then
            if last and v-last > gap then cut,gap=last,v-last end
            last=v
        end
    end
    local objects = {}
    if not cut or gap < 12 then return objects end
    for y,row in ipairs(pixels) do
        for x,v in ipairs(row) do
            if v>cut and (x==1 or row[x-1]<=cut) and (y==1 or pixels[y-1][x]<=cut) then
                local w,h=0,0
                while row[x+w] and row[x+w]>cut do w=w+1 end
                while pixels[y+h] and pixels[y+h][x] and pixels[y+h][x]>cut do h=h+1 end
                if w==h and w%2==0 then
                    local sums,valid={0,0,0,0},true
                    for j=0,h-1 do
                        for i=0,w-1 do
                            local value=pixels[y+j][x+i]
                            if not value or value<=cut then valid=false; break end
                            local q=1+floor(2*j/h)*2+floor(2*i/w)
                            sums[q]=sums[q]+value*4/(w*h)
                        end
                    end
                    if valid then
                        table.insert(objects,{x=x/w,y=y/h,pattern=sums,size=w})
                    end
                end
            end
        end
    end
    return objects
end

local function find(objects,pattern,tolerance)
    local result
    for _,point in ipairs(objects) do
        if distance(point.pattern,pattern)<=tolerance then
            if result then return nil,"ambiguous" end
            result=point
        end
    end
    return result,"lost"
end

local function median(series)
    table.sort(series)
    return series[floor(#series/2)+1]
end

if input.demonstrations then
    local clips,used,frames,steps={}, {},0,0
    assert(#input.demonstrations>=2,"need independent approaches")
    for _,demo in ipairs(input.demonstrations) do
        local clip={points={},keys={}}
        assert(#demo.frames==#demo.steps+1 and #demo.steps>=2,"incomplete demonstration")
        for i,frame in ipairs(demo.frames) do
            assert(frame.frame_ref and not used[frame.frame_ref] and frame.frame_seq==i
                and frame.observed_after_step==i-1,"stale, missing or reused frame")
            used[frame.frame_ref]=true
            clip.points[i]=detect(frame)
            assert(#clip.points[i]>=3,"not enough reference points")
            frames=frames+1
            if i<=#demo.steps then
                local event=demo.steps[i]
                assert(event.frame_ref==frame.frame_ref and event.step_seq==i
                    and type(event.key)=="string","unconfirmed step")
                clip.keys[i]=event.key
                steps=steps+1
            end
        end
        table.insert(clips,clip)
    end
    local candidates=clips[1].points[1]
    local effects,actor,noise={},nil,0
    for _,clip in ipairs(clips) do
        for i,key in ipairs(clip.keys) do
            local tracks,vx,vy={},{},{}
            for n,candidate in ipairs(candidates) do
                local a=find(clip.points[i],candidate.pattern,10)
                local b=find(clip.points[i+1],candidate.pattern,10)
                if a and b then
                    local dx,dy=b.x-a.x,b.y-a.y
                    tracks[n]={dx,dy}
                    table.insert(vx,dx)
                    table.insert(vy,dy)
                    noise=max(noise,distance(a.pattern,b.pattern))
                end
            end
            assert(#vx>=3,"no stable background")
            local camera_x,camera_y=median(vx),median(vy)
            local mover
            for n,t in pairs(tracks) do
                local dx,dy=t[1]-camera_x,t[2]-camera_y
                if abs(dx)+abs(dy)>0.25 then
                    assert(not mover and (not actor or actor==n),"ambiguous control")
                    mover,actor=n,n
                    local known=effects[key]
                    assert(not known or (known.dx==dx and known.dy==dy),"contradictory key effects")
                    effects[key]={key=key,dx=dx,dy=dy,count=(known and known.count or 0)+1}
                end
            end
            assert(mover,"step did not produce visible motion")
        end
    end
    local tolerance=max(4,noise*2)
    local moves={}
    for _,effect in pairs(effects) do
        assert(effect.count>=2,"unconfirmed key effect")
        table.insert(moves,effect)
    end
    table.sort(moves,function(a,b) return a.key<b.key end)
    local function gap(points,other)
        local me=find(points,candidates[actor].pattern,tolerance)
        local goal=find(points,other.pattern,tolerance)
        if not me or not goal then return nil end
        return abs(goal.x-me.x)+abs(goal.y-me.y)
    end
    local target,standoff,first_x,first_y,different
    for _,clip in ipairs(clips) do
        local winner,best,tied=nil,math.huge,false
        for n,candidate in ipairs(candidates) do
            if n~=actor then
                local initial=gap(clip.points[1],candidate)
                local final=gap(clip.points[#clip.points],candidate)
                if initial and final and final<initial then
                    if final<best then winner,best,tied=n,final,false
                    elseif final==best then tied=true end
                end
            end
        end
        assert(winner and not tied and (not target or target==winner)
            and (not standoff or standoff==best),"approaches do not identify one destination")
        target,standoff=winner,best
        local start=find(clip.points[1],candidates[actor].pattern,tolerance)
        local destination=find(clip.points[1],candidates[target].pattern,tolerance)
        local x,y=destination.x-start.x,destination.y-start.y
        if first_x and (x~=first_x or y~=first_y) then different=true end
        first_x,first_y=x,y
    end
    assert(different,"need another starting viewpoint")
    local negatives={}
    for n,candidate in ipairs(candidates) do
        if n~=target and n~=actor then
            assert(distance(candidates[target].pattern,candidate.pattern)>2*tolerance,"confusable target")
            table.insert(negatives,candidate.pattern)
        end
    end
    return {actor=candidates[actor].pattern,target=candidates[target].pattern,
        tolerance=tolerance,moves=moves,standoff=standoff,negatives=negatives,
        evidence={clips=#clips,frames=frames,steps=steps}}
end

if input.intent.pause then return {summary="paused"} end
local settings,frame,prior=input.settings,input.observation,input.state
if prior.blocked then return {summary="effect unconfirmed",state=prior} end
local objects=detect(frame)
local me=find(objects,settings.actor,settings.tolerance)
local target,reason=find(objects,settings.target,settings.tolerance)
local state={negatives=prior.negatives or settings.negatives}
if not me then return {summary="actor uncertain",state=state} end
if not target then return {summary=reason,state=state} end
if me.size~=target.size then return {summary="scale uncertain",state=state} end
local error=distance(settings.target,target.pattern)
for _,negative in ipairs(state.negatives) do
    if distance(negative,target.pattern)<=error+settings.tolerance then return {summary="negative match",state=state} end
end
-- Keep bounded negatives only in this intent. A missing or doubled target
-- is insufficient evidence that another patch is a distractor.
for _,p in ipairs(objects) do
    if p~=me and p~=target and distance(p.pattern,target.pattern)>2*settings.tolerance then
        local known=false
        for _,negative in ipairs(state.negatives) do
            if distance(negative,p.pattern)<=settings.tolerance then known=true end
        end
        if not known and #state.negatives<12 then table.insert(state.negatives,p.pattern) end
    end
end
local x,y=target.x-me.x,target.y-me.y
state.x,state.y,state.frame=x,y,frame.frame_seq
-- Require a second view. Drop the track after a gap or an unexpected effect.
if not prior.frame or prior.frame+1~=state.frame then
    return {state=state,summary="confirming"}
end
if prior.step and prior.step~=frame.observed_after_step then return {summary="stale effect"} end
if prior.step and x==prior.from_x and y==prior.from_y then
    return {state={blocked=true},summary="effect unconfirmed"}
end
if prior.x~=x or prior.y~=y then return {state=state,summary="motion changed"} end
local current=abs(x)+abs(y)
if current<=settings.standoff then return {state=state,summary="holding"} end
-- This selector can be authored and tested independently. Only return a
-- learned key. The controller below checks the proposed movement again.
local function choose(view)
    -- BEGIN SELECTOR
    local best,utility=nil,0
    for _,m in ipairs(view.moves) do
        local after=math.abs(view.x-m.dx)+math.abs(view.y-m.dy)
        local gain=math.abs(view.x)+math.abs(view.y)-after
        if view.previous and view.previous~=m.key then gain=gain-0.1 end
        if m.free and after>=view.standoff and gain>utility then best,utility=m.key,gain end
    end
    return best
    -- END SELECTOR
end
local options,allowed={},{}
for _,m in ipairs(settings.moves) do
    local after=abs(x-m.dx)+abs(y-m.dy)
    local free=true
    for _,p in ipairs(objects) do
        if p.x-me.x==m.dx and p.y-me.y==m.dy then free=false end
    end
    if free and after>=settings.standoff and after<current then
        table.insert(options,{key=m.key,dx=m.dx,dy=m.dy,free=true})
        allowed[m.key]=m
    end
end
if #options==0 then return {state=state,summary="no clear approach"} end
local selected=choose({x=x,y=y,standoff=settings.standoff,previous=prior.key,moves=options})
local best=allowed[selected]
if not best then return {state=state,summary="no clear approach"} end
state.x,state.y=x-best.dx,y-best.dy
state.from_x,state.from_y=x,y
state.key,state.step=best.key,input.step_seq
return {keys={best.key},duration_ms=30,state=state,summary="approaching"}
