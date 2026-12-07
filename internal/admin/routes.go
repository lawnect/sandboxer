package admin

import (
	"crypto/subtle"
	"strconv"
)

func constantTimeEqual(a, b string) bool {
	return subtle.ConstantTimeCompare([]byte(a), []byte(b)) == 1
}

// routes는 /admin/api/v1 아래의 모든 경로를 등록한다.
func (c *Console) routes() {
	// 로그인 없이 부르는 경로
	c.route("GET /setup-state", false, c.setupState)
	c.route("POST /setup", false, c.setup)
	c.route("POST /login", false, c.login)
	c.patterns = append(c.patterns, routePattern{pattern: "GET /sso/start", auth: false}, routePattern{pattern: "GET /sso/callback", auth: false})
	c.mux.HandleFunc("GET "+apiPrefix+"/sso/start", c.ssoStart)
	c.mux.HandleFunc("GET "+apiPrefix+"/sso/callback", c.ssoCallback)
	// 로그인한 관리자만
	c.route("GET /session", true, c.session)
	c.route("POST /logout", true, c.logout)
	c.route("GET /overview", true, c.overview)
	c.route("GET /hosts", true, c.listHosts)
	c.route("POST /hosts", true, c.createHost)
	c.route("GET /hosts/{id}", true, c.getHost)
	c.route("PUT /hosts/{id}", true, c.updateHost)
	c.route("DELETE /hosts/{id}", true, c.deleteHost)
	c.route("POST /hosts/{id}/keys", true, c.addHostKey)
	c.route("DELETE /hosts/{id}/keys/{kid}", true, c.removeHostKey)
	c.route("GET /software", true, c.getSoftware)
	c.route("PUT /software", true, c.putSoftware)
	c.route("GET /network", true, c.getNetwork)
	c.route("PUT /network", true, c.putNetwork)
	c.route("GET /sso", true, c.getSSO)
	c.route("PUT /sso", true, c.putSSO)
	c.route("DELETE /sso", true, c.resetSSO)
	c.route("POST /sso/test", true, c.testSSO)
	c.route("GET /images", true, c.listImages)
	c.route("POST /images/build", true, c.startBuild)
	c.route("GET /images/build", true, c.buildStatus)
	c.route("GET /admins", true, c.listAdmins)
	c.route("POST /admins", true, c.createAdmin)
	c.route("DELETE /admins/{id}", true, c.deleteAdmin)
	c.route("PUT /admins/{id}/password", true, c.changePassword)
	c.route("GET /audit", true, c.listAudit)
}

func (c *Console) setupState(cl *call) (any, error) {
	required, err := c.store.SetupRequired(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	passwordAllowed, ssoAllowedNow, err := c.signInOptions(cl.r, required)
	if err != nil {
		return nil, internal(err)
	}
	return map[string]any{
		"setupRequired": required,
		"signIn": map[string]bool{
			"password": passwordAllowed,
			"sso":      ssoAllowedNow,
		},
	}, nil
}

func (c *Console) setup(cl *call) (any, error) {
	var in struct {
		Code     string `json:"code"`
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	admin, e := c.store.Setup(cl.r.Context(), in.Code, in.Name, in.Password, cl.who)
	if e != nil {
		return nil, e
	}
	return created{map[string]any{"admin": admin}}, nil
}

func (c *Console) login(cl *call) (any, error) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	settings, _, _, _, err := c.store.SSO(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	if settings.Enabled && !settings.PasswordLogin && !c.isLocalAdminRequest(cl.r) {
		return nil, forbidden("password_login_disabled", "password sign-in is disabled on public addresses; sign in with SSO")
	}
	session, e := c.store.Login(cl.r.Context(), in.Name, in.Password, cl.who)
	if e != nil {
		return nil, e
	}
	setSessionCookie(cl.w, cl.r, session.Token, session.ExpiresAt)
	return map[string]any{"admin": session.Admin, "csrfToken": session.CSRF}, nil
}

func (c *Console) session(cl *call) (any, error) {
	return map[string]any{"admin": cl.p.Admin, "csrfToken": cl.p.CSRF}, nil
}

func (c *Console) logout(cl *call) (any, error) {
	idToken, ssoIssuer := cl.p.SSOIDToken, cl.p.SSOIssuer
	if e := c.store.Logout(cl.r.Context(), cl.p, cl.ip); e != nil {
		return nil, e
	}
	clearSessionCookie(cl.w, cl.r)
	if logoutURL := c.ssoLogoutURL(cl.r, idToken, ssoIssuer); logoutURL != "" {
		return map[string]string{"logoutUrl": logoutURL}, nil
	}
	return noContent{}, nil
}

func (c *Console) overview(cl *call) (any, error) {
	ctx := cl.r.Context()
	out := map[string]any{"builderEnabled": c.builder.Enabled(), "proxySessions": c.egress.Sessions()}
	image, err := c.catalog.Current()
	if err != nil {
		// 이미지 폴더를 읽지 못해도 개요의 나머지는 보여 준다.
		cl.logSoft("could not read the image directory", err)
		out["imageError"] = true
	}
	out["image"] = image
	total, enabled, err := c.store.CountHosts(ctx)
	if err != nil {
		return nil, internal(err)
	}
	out["hosts"] = map[string]int{"total": total, "enabled": enabled}
	page, err := c.store.ListAudit(ctx, AuditQuery{Limit: 5})
	if err != nil {
		return nil, internal(err)
	}
	out["recentChanges"] = page.Entries
	return out, nil
}

func (c *Console) listHosts(cl *call) (any, error) {
	hosts, err := c.store.ListHosts(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return map[string]any{"hosts": hosts}, nil
}

func (c *Console) createHost(cl *call) (any, error) {
	var in HostInput
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	host, e := c.store.CreateHost(cl.r.Context(), cl.who, in)
	if e != nil {
		return nil, e
	}
	return created{host}, nil
}

func (c *Console) getHost(cl *call) (any, error) {
	host, e := c.store.GetHost(cl.r.Context(), cl.r.PathValue("id"))
	if e != nil {
		return nil, e
	}
	return host, nil
}

func (c *Console) updateHost(cl *call) (any, error) {
	var in HostUpdate
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	host, e := c.store.UpdateHost(cl.r.Context(), cl.who, cl.r.PathValue("id"), in)
	if e != nil {
		return nil, e
	}
	return host, nil
}

func (c *Console) deleteHost(cl *call) (any, error) {
	if e := c.store.DeleteHost(cl.r.Context(), cl.who, cl.r.PathValue("id")); e != nil {
		return nil, e
	}
	return noContent{}, nil
}

func (c *Console) addHostKey(cl *call) (any, error) {
	var in KeyInput
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	host, e := c.store.AddHostKey(cl.r.Context(), cl.who, cl.r.PathValue("id"), in)
	if e != nil {
		return nil, e
	}
	return created{host}, nil
}

func (c *Console) removeHostKey(cl *call) (any, error) {
	host, e := c.store.RemoveHostKey(cl.r.Context(), cl.who, cl.r.PathValue("id"), cl.r.PathValue("kid"))
	if e != nil {
		return nil, e
	}
	return host, nil
}

func (c *Console) getSoftware(cl *call) (any, error) {
	lists, err := c.store.Software(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return lists, nil
}

func (c *Console) putSoftware(cl *call) (any, error) {
	var in SoftwareLists
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	lists, e := c.store.UpdateSoftware(cl.r.Context(), cl.who, in)
	if e != nil {
		return nil, e
	}
	return lists, nil
}

func (c *Console) getNetwork(cl *call) (any, error) {
	view, err := c.store.Network(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return view, nil
}

func (c *Console) putNetwork(cl *call) (any, error) {
	var in NetworkInput
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	c.egressMu.Lock()
	defer c.egressMu.Unlock()
	view, policy, e := c.store.UpdateNetwork(cl.r.Context(), cl.who, in)
	if e != nil {
		return nil, e
	}
	// 커밋이 끝난 뒤에 Wisp의 정책을 바꾼다. 새로 여는 연결부터 바로 적용된다(재시작 없음).
	c.egress.Set(policy)
	return view, nil
}

func (c *Console) listImages(cl *call) (any, error) {
	images, err := c.catalog.List()
	if err != nil {
		return nil, internal(err)
	}
	lists, err := c.store.Software(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	build, err := c.builder.Status(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	out := map[string]any{"images": images, "builder": build, "softwareUpdatedAt": lists.UpdatedAt}
	// 목록을 저장한 뒤 이미지를 다시 만들지 않았다면 알려 준다.
	changed := false
	for _, image := range images {
		if image.Current && lists.UpdatedAt != "" && lists.UpdatedAt > image.BuiltAt {
			changed = true
		}
	}
	out["softwareChangedSinceBuild"] = changed
	return out, nil
}

func (c *Console) startBuild(cl *call) (any, error) {
	var in struct {
		Level int `json:"level"`
	}
	if cl.r.ContentLength != 0 {
		if e := decode(cl, &in); e != nil {
			return nil, e
		}
	}
	info, e := c.builder.Start(cl.r.Context(), cl.who, in.Level)
	if e != nil {
		return nil, e
	}
	return accepted{info}, nil
}

func (c *Console) buildStatus(cl *call) (any, error) {
	status, err := c.builder.Status(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return status, nil
}

func (c *Console) listAdmins(cl *call) (any, error) {
	admins, err := c.store.ListAdmins(cl.r.Context())
	if err != nil {
		return nil, internal(err)
	}
	return map[string]any{"admins": admins}, nil
}

func (c *Console) createAdmin(cl *call) (any, error) {
	var in struct {
		Name     string `json:"name"`
		Password string `json:"password"`
	}
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	admin, e := c.store.CreateAdmin(cl.r.Context(), cl.who, in.Name, in.Password)
	if e != nil {
		return nil, e
	}
	return created{admin}, nil
}

func (c *Console) deleteAdmin(cl *call) (any, error) {
	if e := c.store.DeleteAdmin(cl.r.Context(), cl.who, cl.r.PathValue("id")); e != nil {
		return nil, e
	}
	return noContent{}, nil
}

func (c *Console) changePassword(cl *call) (any, error) {
	var in struct {
		CurrentPassword string `json:"currentPassword"`
		NewPassword     string `json:"newPassword"`
	}
	if e := decode(cl, &in); e != nil {
		return nil, e
	}
	if e := c.store.ChangePassword(cl.r.Context(), cl.p, cl.ip, cl.r.PathValue("id"), in.CurrentPassword, in.NewPassword); e != nil {
		return nil, e
	}
	return noContent{}, nil
}

func (c *Console) listAudit(cl *call) (any, error) {
	q := cl.r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	page, err := c.store.ListAudit(cl.r.Context(), AuditQuery{Limit: limit, Offset: offset, Category: q.Get("category"), Text: q.Get("q")})
	if err != nil {
		return nil, internal(err)
	}
	return page, nil
}
