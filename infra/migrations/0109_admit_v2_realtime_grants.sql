-- Plan 39 R3 (ADR-151 §4.3, ADR-139): sema_admit_v2 is sema_admit_v1 with realtime client
-- secrets. p_realtime selects which grants this admission may redeem: an ordinary grant
-- (no payer) on the native app routes, or a realtime client secret (payer set, minted by an
-- issuer_key_id or an app-bound issuer) on /v1/realtime only, so a metered secret can never
-- open a session that skips per-second billing. Revoked grants (revoked_at) are refused.
-- Everything else is unchanged; v1 stays deployed and is never replaced.

-- Never replace a deployed version in place. Future behavioral changes use v3.
DO $$
BEGIN
IF to_regprocedure('sema_admit_v2(text,bigint,text,text,text,text,text,text,timestamp with time zone,double precision,boolean,text,boolean)') IS NOT NULL THEN
    RETURN;
END IF;
EXECUTE $create$
CREATE FUNCTION sema_admit_v2(
    p_member TEXT,p_epoch BIGINT,p_tenant TEXT,p_app TEXT,p_spec TEXT,
    p_grant TEXT,p_request TEXT,p_session TEXT,p_presented TIMESTAMPTZ,
    p_queue_seconds DOUBLE PRECISION,p_resident BOOLEAN,p_resume TEXT,
    p_realtime BOOLEAN
) RETURNS TABLE (
    outcome TEXT,session_id TEXT,replica_id TEXT,endpoint TEXT,generation BIGINT,
    ingress TEXT,ice TEXT,max_duration_s INTEGER,prefix_ms DOUBLE PRECISION,
    pick_ms DOUBLE PRECISION,writes_ms DOUBLE PRECISION,presented_at TIMESTAMPTZ
) LANGUAGE plpgsql VOLATILE AS $body$
DECLARE
    v_live BOOLEAN;
    v_spec TEXT;
    v_revision TEXT;
    v_mode TEXT;
    v_grant app_session_grants%ROWTYPE;
    v_org_limit INTEGER;
    v_app_limit INTEGER;
    v_duration INTEGER;
    v_org_held BIGINT;
    v_app_held BIGINT;
    v_older BIGINT;
    v_room BIGINT := -1;
    v_free BIGINT;
    v_org_queue INTEGER;
    v_app_queue INTEGER;
    v_org_queued BIGINT;
    v_app_queued BIGINT;
    v_queued BOOLEAN;
    v_wait TEXT;
    v_rows BIGINT;
    v_start TIMESTAMPTZ := clock_timestamp();
    v_pick TIMESTAMPTZ;
    v_write TIMESTAMPTZ;
    v_lock TEXT;
BEGIN
    -- Lock order matches Go: gateway member -> org -> registry -> grant+issuer ->
    -- org/app quota -> replica+agent. Counts are separate VOLATILE SQL statements,
    -- so their READ COMMITTED snapshots follow the quota locks. No sleeping in SQL.
    prefix_ms:=0;pick_ms:=0;writes_ms:=0;max_duration_s:=0;
    presented_at:=COALESCE(p_presented,clock_timestamp());
    -- A cache may suggest a tenant, but only this grant read establishes its authority.
    PERFORM g.token_hash FROM app_session_grants g JOIN app_org_service_keys k ON k.key_id=CASE WHEN p_realtime THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
        AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=p_realtime
      WHERE g.token_hash=p_grant AND g.org_id=p_tenant AND g.app=p_app AND g.audience='app-websocket'
        AND g.expires_at>sema_admit_v2.presented_at AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
        AND (g.session_id IS NULL OR g.admission_request=p_request);
    IF NOT FOUND THEN outcome:='grant_invalid';RETURN NEXT;RETURN;END IF;
    SELECT m.epoch=p_epoch AND m.expires_at>now() INTO v_live
      FROM app_members m WHERE m.member_id=p_member FOR KEY SHARE;
    IF NOT COALESCE(v_live,false) THEN outcome:='fenced';RETURN NEXT;RETURN;END IF;
    PERFORM o.org_id FROM app_organizations o WHERE o.org_id=p_tenant FOR SHARE;
    IF NOT FOUND THEN outcome:='grant_invalid';RETURN NEXT;RETURN;END IF;
    SELECT r.spec_sha256 INTO v_spec FROM app_registry r
      WHERE r.app=p_app AND r.tenant_id=p_tenant AND r.state='active' FOR SHARE;
    IF NOT FOUND THEN outcome:='unavailable';RETURN NEXT;RETURN;END IF;
    SELECT rs.active_revision_id,rs.admission_mode INTO v_revision,v_mode
      FROM app_org_revision_state rs WHERE rs.org_id=p_tenant AND rs.app=p_app;
    IF NOT FOUND THEN outcome:='unavailable';RETURN NEXT;RETURN;END IF;
    IF v_mode IN ('paused','suspended') THEN outcome:=v_mode;RETURN NEXT;RETURN;END IF;
    IF v_spec<>p_spec THEN outcome:='revision_changed';RETURN NEXT;RETURN;END IF;

    SELECT g.* INTO v_grant FROM app_session_grants g
      JOIN app_org_service_keys k ON k.key_id=CASE WHEN p_realtime THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
        AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=p_realtime
      WHERE g.token_hash=p_grant AND g.org_id=p_tenant AND g.app=p_app
        AND g.audience='app-websocket' AND g.expires_at>sema_admit_v2.presented_at
        AND k.revoked_at IS NULL AND k.expires_at>clock_timestamp()
      FOR UPDATE OF g FOR SHARE OF k;
    IF NOT FOUND THEN outcome:='grant_invalid';RETURN NEXT;RETURN;END IF;
    IF v_grant.session_id IS NOT NULL THEN
        -- Only this same request on this still-live gateway may recover its own claim.
        IF v_grant.admission_request=p_request THEN
            SELECT s.session_id,r.replica_id,r.endpoint,r.generation,
                   COALESCE(r.ingress_identity,''),COALESCE(r.ice_address,''),v_grant.admission_max_duration_s
              INTO session_id,replica_id,endpoint,generation,ingress,ice,max_duration_s
              FROM app_sessions s JOIN app_replicas r ON r.replica_id=s.replica_id AND r.generation=s.generation
              JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch
              WHERE s.session_id=v_grant.session_id AND s.gateway_id=p_member AND s.gateway_epoch=p_epoch
                AND s.state='admitted' AND s.admitted_at+interval '30 seconds'>clock_timestamp()
                AND r.state IN ('ready','draining') AND ag.expires_at>clock_timestamp()
                AND EXISTS(SELECT 1 FROM app_members live WHERE live.member_id=p_member AND live.epoch=p_epoch AND live.expires_at>clock_timestamp());
            IF FOUND THEN outcome:='admitted';RETURN NEXT;RETURN;END IF;
        END IF;
        outcome:='grant_invalid';RETURN NEXT;RETURN;
    END IF;

    WITH quota AS MATERIALIZED (
        SELECT l.app,l.max_held FROM app_org_session_limits l
          WHERE l.org_id=p_tenant AND l.app IN ('',p_app) AND l.max_held IS NOT NULL
          ORDER BY l.app FOR UPDATE
    ) SELECT COALESCE((SELECT q.max_held FROM quota q WHERE q.app=''),0),
             COALESCE((SELECT q.max_held FROM quota q WHERE q.app=p_app),0),
             COALESCE((SELECT min(l.max_duration_s) FROM app_org_session_limits l WHERE l.org_id=p_tenant AND l.app IN ('',p_app)),86400)
      INTO v_org_limit,v_app_limit,v_duration;
    -- A catalog session (a realtime grant paid by another org) is capped per payer and by the
    -- replicas, not by the owner org's own session and duration limits.
    IF COALESCE(v_grant.payer_org_id<>v_grant.org_id,false) THEN
        v_org_limit:=0;v_app_limit:=0;v_duration:=v_grant.max_duration_s;
    END IF;
    max_duration_s:=LEAST(v_grant.max_duration_s,v_duration);
    SELECT count(*),count(*) FILTER(WHERE s.app=p_app) INTO v_org_held,v_app_held
      FROM app_sessions s WHERE s.tenant_id=p_tenant AND s.state<>'ended'
        AND EXISTS(SELECT 1 FROM app_org_session_limits l WHERE l.org_id=p_tenant AND l.app IN ('',p_app) AND l.max_held IS NOT NULL);
    IF v_org_limit>0 THEN v_room:=GREATEST(v_org_limit-v_org_held,0);END IF;
    IF v_app_limit>0 THEN
        IF v_room<0 THEN v_room:=GREATEST(v_app_limit-v_app_held,0);
        ELSE v_room:=LEAST(v_room,GREATEST(v_app_limit-v_app_held,0));END IF;
    END IF;
    IF v_room=0 THEN v_wait:='quota';END IF;
    SELECT count(*) INTO v_older FROM app_waiters w WHERE w.app=p_app
      AND w.expires_at>clock_timestamp() AND w.grant_hash IS NOT NULL AND w.grant_hash<>p_grant
      AND w.created_at<COALESCE((SELECT own.created_at FROM app_waiters own WHERE own.grant_hash=p_grant AND own.expires_at>clock_timestamp()),clock_timestamp());
    IF v_wait IS NULL AND v_older>0 THEN
        IF v_room>=0 AND v_room<=v_older THEN v_wait:='quota';
        ELSE
            SELECT COALESCE(sum(r.capacity-r.held),0) INTO v_free FROM app_replicas r
              JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp()
              WHERE r.app=p_app AND r.spec_sha256=p_spec AND r.org_revision_id=v_revision
                AND r.state='ready' AND r.held<r.capacity
                AND (r.suspect_at IS NULL OR r.suspect_at<clock_timestamp()-interval '30 seconds')
                AND (r.ingress_identity IS NULL OR r.gateway_path_generation=r.generation)
                AND (NOT p_resident OR r.ingress_identity IS NOT NULL);
            IF v_free<=v_older THEN v_wait:='capacity';END IF;
        END IF;
    END IF;
    prefix_ms:=EXTRACT(EPOCH FROM clock_timestamp()-v_start)*1000;
    v_pick:=clock_timestamp();
    IF v_wait IS NULL THEN
        SELECT r.replica_id,r.endpoint,r.generation,COALESCE(r.ingress_identity,''),COALESCE(r.ice_address,'')
          INTO replica_id,endpoint,generation,ingress,ice
          FROM app_replicas r JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp()
          WHERE r.app=p_app AND r.spec_sha256=p_spec AND r.org_revision_id=v_revision
            AND r.state='ready' AND r.held<r.capacity
            AND (r.suspect_at IS NULL OR r.suspect_at<clock_timestamp()-interval '30 seconds')
            AND (r.ingress_identity IS NULL OR r.gateway_path_generation=r.generation)
            AND (NOT p_resident OR r.ingress_identity IS NOT NULL)
          ORDER BY r.held,r.replica_id LIMIT 1 FOR UPDATE OF r SKIP LOCKED FOR SHARE OF ag SKIP LOCKED;
        IF NOT FOUND THEN
            -- Same bounded waiting pick as Go: locked free rows are not absent capacity.
            BEGIN
                v_lock:=current_setting('lock_timeout');
                PERFORM set_config('lock_timeout','200ms',true);
                SELECT r.replica_id,r.endpoint,r.generation,COALESCE(r.ingress_identity,''),COALESCE(r.ice_address,'')
                  INTO replica_id,endpoint,generation,ingress,ice
                  FROM app_replicas r JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch AND ag.expires_at>clock_timestamp()
                  WHERE r.app=p_app AND r.spec_sha256=p_spec AND r.org_revision_id=v_revision
                    AND r.state='ready' AND r.held<r.capacity
                    AND (r.suspect_at IS NULL OR r.suspect_at<clock_timestamp()-interval '30 seconds')
                    AND (r.ingress_identity IS NULL OR r.gateway_path_generation=r.generation)
                    AND (NOT p_resident OR r.ingress_identity IS NOT NULL)
                  ORDER BY r.held,r.replica_id LIMIT 1 FOR UPDATE OF r FOR SHARE OF ag SKIP LOCKED;
                IF NOT FOUND THEN v_wait:='capacity';END IF;
                PERFORM set_config('lock_timeout',v_lock,true);
            EXCEPTION WHEN lock_not_available THEN outcome:='replicas_busy';RETURN NEXT;RETURN;
            END;
        END IF;
    END IF;
    pick_ms:=EXTRACT(EPOCH FROM clock_timestamp()-v_pick)*1000;
    IF v_wait IS NOT NULL THEN
        SELECT COALESCE(max(l.max_queued) FILTER(WHERE l.app=''),0),COALESCE(max(l.max_queued) FILTER(WHERE l.app=p_app),0)
          INTO v_org_queue,v_app_queue FROM app_org_session_limits l WHERE l.org_id=p_tenant AND l.app IN ('',p_app);
        IF v_org_queue>0 OR v_app_queue>0 THEN
            PERFORM pg_advisory_xact_lock(hashtextextended('org-queue/'||p_tenant,0));
            SELECT count(*),count(*) FILTER(WHERE w.app=p_app),COALESCE(bool_or(w.grant_hash=p_grant),false)
              INTO v_org_queued,v_app_queued,v_queued FROM app_waiters w JOIN app_registry r ON r.app=w.app
              WHERE r.tenant_id=p_tenant AND (v_org_queue>0 OR w.app=p_app) AND w.expires_at>statement_timestamp();
            IF NOT v_queued AND ((v_org_queue>0 AND v_org_queued>=v_org_queue) OR (v_app_queue>0 AND v_app_queued>=v_app_queue)) THEN
                outcome:='queue_full';RETURN NEXT;RETURN;
            END IF;
        END IF;
        INSERT INTO app_waiters AS waiting (waiter_id,app,gateway_id,expires_at,grant_hash,reason)
          SELECT p_request,p_app,p_member,clock_timestamp()+make_interval(secs=>p_queue_seconds),g.token_hash,v_wait
          FROM app_session_grants g WHERE g.token_hash=p_grant AND p_queue_seconds>0
          ON CONFLICT(grant_hash) DO UPDATE SET waiter_id=EXCLUDED.waiter_id,gateway_id=EXCLUDED.gateway_id,expires_at=EXCLUDED.expires_at,reason=EXCLUDED.reason
          WHERE waiting.expires_at<=clock_timestamp() OR waiting.waiter_id=EXCLUDED.waiter_id;
        outcome:='wait_'||v_wait;RETURN NEXT;RETURN;
    END IF;
    v_write:=clock_timestamp();
    -- A failed post-write check must raise, so every speculative write rolls back together.
    BEGIN
        UPDATE app_replicas r SET held=r.held+1,updated_at=now() WHERE r.replica_id=sema_admit_v2.replica_id;
        INSERT INTO app_sessions(session_id,tenant_id,app,replica_id,generation,gateway_id,gateway_epoch,state,admitted_at,upstream_touched,attachment_epoch,resume_hash)
          VALUES(p_session,p_tenant,p_app,replica_id,generation,p_member,p_epoch,'admitted',clock_timestamp(),false,CASE WHEN p_resident THEN 1 END,NULLIF(p_resume,''));
        SELECT m.expires_at>clock_timestamp() AND ag.expires_at>clock_timestamp() INTO v_live
          FROM app_members m,app_replicas r JOIN app_members ag ON ag.member_id=r.agent_id AND ag.epoch=r.agent_epoch
          WHERE m.member_id=p_member AND m.epoch=p_epoch AND r.replica_id=sema_admit_v2.replica_id;
        IF NOT COALESCE(v_live,false) THEN RAISE SQLSTATE 'SA001';END IF;
        UPDATE app_session_grants g SET session_id=p_session,admission_request=p_request,admission_max_duration_s=sema_admit_v2.max_duration_s
          FROM app_org_service_keys k WHERE g.token_hash=p_grant AND g.session_id IS NULL AND g.expires_at>sema_admit_v2.presented_at
            AND k.key_id=CASE WHEN p_realtime THEN COALESCE(g.issuer_key_id,g.issuer_id) ELSE g.issuer_id END
        AND g.revoked_at IS NULL AND (g.payer_org_id IS NOT NULL)=p_realtime AND k.expires_at>clock_timestamp() AND k.revoked_at IS NULL;
        GET DIAGNOSTICS v_rows=ROW_COUNT;
        IF v_rows<>1 THEN RAISE SQLSTATE 'SA002';END IF;
        UPDATE app_sessions s SET org_revision_id=v_revision,allocation_id=(
            SELECT al.allocation_id FROM app_allocations al JOIN app_replicas r ON r.agent_id=al.allocation_id
            WHERE r.replica_id=s.replica_id AND al.app=s.app AND al.spec_sha256=r.spec_sha256 AND al.state='running')
          WHERE s.session_id=p_session;
        DELETE FROM app_waiters w WHERE w.grant_hash=p_grant;
    EXCEPTION
        WHEN SQLSTATE 'SA001' THEN outcome:='fenced';RETURN NEXT;RETURN;
        WHEN SQLSTATE 'SA002' THEN outcome:='grant_invalid';RETURN NEXT;RETURN;
    END;
    writes_ms:=EXTRACT(EPOCH FROM clock_timestamp()-v_write)*1000;
    session_id:=p_session;outcome:='admitted';RETURN NEXT;
END;
$body$
$create$;
END;
$$;
