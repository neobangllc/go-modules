import assert from "node:assert/strict";
import { afterEach, test } from "node:test";

const ENV_KEYS = [
  "NEXT_PUBLIC_APP_URL",
  "NEXT_PUBLIC_API_BASE_URL",
  "NEXT_PUBLIC_APP_NAME",
  "NEXT_PUBLIC_AUTH_EMAIL_ENABLED",
  "NEXT_PUBLIC_AUTH_OAUTH_PROVIDERS",
  "NEXT_PUBLIC_DEFAULT_PLAN",
  "NEXT_PUBLIC_DEFAULT_INTERVAL",
  "NEXT_PUBLIC_DEFAULT_CREDITS_QUANTITY",
  "NEXT_PUBLIC_STRIPE_SUCCESS_PATH",
  "NEXT_PUBLIC_STRIPE_CANCEL_PATH"
] as const;

const originalFetch = globalThis.fetch;

test("credit purchase confirmation reads an authenticated result without triggering fulfillment", async () => {
  const api = loadApiModule();
  let url = "";
  let options: RequestInit | undefined;
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    url = String(input); options = init;
    return jsonResponse(200, { code: 200, data: { state: "processing", credits_granted: 0 } });
  }) as typeof fetch;
  assert.deepEqual(await api.getCreditCheckoutResult("fake-token", "cs_example"), { state: "processing", credits_granted: 0 });
  assert.equal(url, "https://api.example.com/api/v1/billing/credit-checkouts/cs_example");
  assert.equal(options?.method || "GET", "GET");
  assert.equal(new Headers(options?.headers).get("Authorization"), "Bearer fake-token");
});

test("explicit credit confirmation is an authenticated idempotent POST", async () => {
 const api=loadApiModule();let url="";let options:RequestInit|undefined;
 globalThis.fetch=(async(input:string|URL|Request,init?:RequestInit)=>{url=String(input);options=init;return jsonResponse(200,{code:200,data:{state:"fulfilled",credits_granted:100}});}) as typeof fetch;
 assert.equal((await api.confirmCreditCheckout("fake-token","cs_example")).credits_granted,100);
 assert.equal(url,"https://api.example.com/api/v1/billing/credit-checkouts/cs_example/confirmation");
 assert.equal(options?.method,"POST");
 assert.equal(new Headers(options?.headers).get("Idempotency-Key"),"cs_example");
 assert.equal(new Headers(options?.headers).get("Authorization"),"Bearer fake-token");
});

function loadApiModule(overrides: Partial<Record<(typeof ENV_KEYS)[number], string>> = {}) {
  for (const key of ENV_KEYS) {
    delete process.env[key];
  }
  process.env.NEXT_PUBLIC_API_BASE_URL = "https://api.example.com/api/v1/";
  for (const [key, value] of Object.entries(overrides)) {
    if (value !== undefined) {
      process.env[key] = value;
    }
  }

  for (const mod of ["../lib/api", "../lib/env", "../lib/auth", "../lib/oauth-flow"]) {
    const modPath = require.resolve(mod);
    delete require.cache[modPath];
  }

  return require("../lib/api") as typeof import("../lib/api");
}

function jsonResponse(status: number, body: unknown) {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "content-type": "application/json" }
  });
}

afterEach(() => {
  globalThis.fetch = originalFetch;
  Object.defineProperty(globalThis, "window", { configurable: true, value: undefined });
});

test("authenticated 401 clears only the stored matching session", async () => {
  const values = new Map<string, string>();
  Object.defineProperty(globalThis, "window", {
    configurable: true,
    value: {
      localStorage: {
        getItem: (key: string) => values.get(key) ?? null,
        setItem: (key: string, value: string) => values.set(key, value),
        removeItem: (key: string) => values.delete(key)
      },
      dispatchEvent: () => true
    }
  });
  const api = loadApiModule();
  const auth = require("../lib/auth") as typeof import("../lib/auth");
  auth.writeSession({
    token: "stale-token",
    expires_at: new Date(Date.now() + 60_000).toISOString(),
    user: { id: "user_1", email: "user@example.com" }
  });
  globalThis.fetch = (async () => jsonResponse(401, { code: 401, msg: "invalid token", data: null })) as typeof fetch;

  await assert.rejects(api.getAccountProfile("stale-token"), api.ApiError);
  assert.equal(auth.readSession(), null);
});

test("apiRequest builds auth and json headers against normalized api base url", async () => {
  const api = loadApiModule();
  let requestURL = "";
  let requestInit: RequestInit | undefined;

  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    requestURL = typeof input === "string" ? input : String(input);
    requestInit = init;
    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: { ok: true }
    });
  }) as typeof fetch;

  const data = await api.apiRequest<{ ok: boolean }>("/demo", {
    method: "POST",
    authToken: "jwt-token",
    json: { hello: "world" }
  });

  const headers = new Headers(requestInit?.headers);

  assert.deepEqual(data, { ok: true });
  assert.equal(requestURL, "https://api.example.com/api/v1/demo");
  assert.equal(headers.get("Accept"), "application/json");
  assert.equal(headers.get("Content-Type"), "application/json");
  assert.equal(headers.get("Authorization"), "Bearer jwt-token");
  assert.equal(requestInit?.body, JSON.stringify({ hello: "world" }));
});

test("apiRequest throws ApiError on transport or envelope failure", async () => {
  const api = loadApiModule();

  globalThis.fetch = (async () =>
    jsonResponse(200, {
      code: 4001,
      msg: "provider disabled",
      data: { reason: "stripe_disabled" }
    })) as typeof fetch;

  await assert.rejects(
    api.apiRequest("/stripe/checkout/session"),
    (error: unknown) => {
      assert.ok(error instanceof api.ApiError);
      assert.equal(error.status, 200);
      assert.equal(error.code, 4001);
      assert.equal(error.message, "provider disabled");
      return true;
    }
  );
});

test("ApiError exposes request id and reason for error reporting", async () => {
  const api = loadApiModule();

  globalThis.fetch = (async () =>
    new Response(JSON.stringify({ code: 400, msg: "auth: invalid code", data: { reason: "AUTH_INVALID_CODE" } }), {
      status: 400,
      headers: { "content-type": "application/json", "x-request-id": "rid-frontend-1" }
    })) as typeof fetch;

  await assert.rejects(api.apiRequest("/auth/verify-code", { method: "POST", json: {} }), (error: unknown) => {
    assert.ok(error instanceof api.ApiError);
    assert.equal(error.requestId, "rid-frontend-1");
    assert.equal(error.reason, "AUTH_INVALID_CODE");
    return true;
  });
});

test("verifyCode forwards a trimmed referral code", async () => {
  const api = loadApiModule();
  let payload: unknown;

  globalThis.fetch = (async (_input: string | URL | Request, init?: RequestInit) => {
    payload = JSON.parse(String(init?.body));
    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        token: "jwt-token",
        expires_at: "2030-01-01T00:00:00Z",
        user: { id: "user_1", email: "user@example.com" }
      }
    });
  }) as typeof fetch;

  await api.verifyCode("user@example.com", "123456", " REF123 ");

  assert.deepEqual(payload, {
    email: "user@example.com",
    code: "123456",
    referral_code: "REF123"
  });
});

test("getOAuthAuthorizeURL uses the selected provider route", async () => {
  const api = loadApiModule();
  let requestURL = "";
	let requestInit: RequestInit | undefined;
	const values = new Map<string, string>();
	Object.defineProperty(globalThis, "window", {
		configurable: true,
		value: {
			sessionStorage: {
				getItem: (key: string) => values.get(key) ?? null,
				setItem: (key: string, value: string) => values.set(key, value),
				removeItem: (key: string) => values.delete(key)
			}
		}
	});

  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    requestURL = typeof input === "string" ? input : String(input);
		requestInit = init;
    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: { redirect_url: "https://github.com/login/oauth/authorize" }
    });
  }) as typeof fetch;

  const redirectURL = await api.getOAuthAuthorizeURL("github");

	assert.match(requestURL, /^https:\/\/api\.example\.com\/api\/v1\/auth\/github\/authorize\?challenge=[A-Za-z0-9_-]{43}$/);
	assert.equal(requestInit?.credentials, "include");
	assert.equal(values.size, 1);
  assert.equal(redirectURL, "https://github.com/login/oauth/authorize");
});

test("capabilities and account profile clients use the published contracts", async () => {
  const api = loadApiModule();
  const calls: Array<{ url: string; method?: string; body?: string }> = [];
  const profile = {
    id: "user_1",
    email: "user@example.com",
    email_verified: true,
    username: "alice",
    avatar_url: "https://example.com/alice.png",
    role: "user",
    credits: 50,
    created_at: "2030-01-01T00:00:00Z",
    updated_at: "2030-01-02T00:00:00Z"
  };
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = String(input);
    calls.push({ url, method: init?.method, body: init?.body ? String(init.body) : undefined });
    if (url.endsWith("/capabilities")) {
      return jsonResponse(200, { code: 200, data: {
        auth: { email_enabled: true, oauth_providers: ["google"] },
        account: { enabled: true },
        billing: { enabled: false, provider: "stripe", offers: { subscriptions: [], lifetime: false, credits: false } },
        referral: { enabled: true }
      } });
    }
    return jsonResponse(200, { code: 200, data: profile });
  }) as typeof fetch;

  const capabilities = await api.getCapabilities();
  const loaded = await api.getAccountProfile("jwt-token");
  const updated = await api.updateAccountProfile("jwt-token", { username: "alice", avatar_url: "" });

  assert.equal(capabilities.billing.enabled, false);
  assert.deepEqual(capabilities.auth, { email_enabled: true, oauth_providers: ["google"] });
  assert.deepEqual(loaded, profile);
  assert.deepEqual(updated, profile);
  assert.equal(calls[1]?.url, "https://api.example.com/api/v1/account/profile");
  assert.equal(calls[2]?.method, "PATCH");
  assert.equal(calls[2]?.body, JSON.stringify({ username: "alice", avatar_url: "" }));
});

test("getSubscription maps provider payment fields into frontend shape", async () => {
  const api = loadApiModule();

  globalThis.fetch = (async () =>
    jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        plan: "pro",
        status: "active",
        billing_cycle: "monthly",
        current_period_end: "2030-02-01T00:00:00Z",
        cancel_at_period_end: false,
        effective_cancel_at: "2030-02-01T00:00:00Z",
        scheduled_change: {plan:"starter",billing_cycle:"monthly",effective_at:"2030-02-01T00:00:00Z"},
        pending_payment: {amount_due:1000,currency:"usd"},
        trial_end: "2030-01-04T00:00:00Z",
        open_invoice: {id:"in_1",hosted_invoice_url:"https://invoice.stripe.com/i/in_1",amount_due:1000,currency:"usd"},
        payment_method: {
          Brand: "visa",
          Last4: "4242",
          ExpMonth: 1,
          ExpYear: 2030
        }
      }
    })) as typeof fetch;

  const subscription = await api.getSubscription("jwt-token");

  assert.deepEqual(subscription, {
    plan: "pro",
    status: "active",
    billing_cycle: "monthly",
    current_period_end: "2030-02-01T00:00:00Z",
    cancel_at_period_end: false,
    effective_cancel_at: "2030-02-01T00:00:00Z",
    scheduled_change: {plan:"starter",billing_cycle:"monthly",effective_at:"2030-02-01T00:00:00Z"},
    pending_payment: {amount_due:1000,currency:"usd"},
    trial_end: "2030-01-04T00:00:00Z",
    open_invoice: {id:"in_1",hosted_invoice_url:"https://invoice.stripe.com/i/in_1",amount_due:1000,currency:"usd"},
    payment_method: {
      brand: "visa",
      last4: "4242",
      exp_month: 1,
      exp_year: 2030
    }
  });
});

test("preview/change subscription and billing portal hit the new billing endpoints", async () => {
  const api = loadApiModule();
  const calls: Array<{ url: string; body: unknown }> = [];

  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === "string" ? input : String(input);
    const body = init?.body ? JSON.parse(String(init.body)) : null;
    calls.push({ url, body });

    if (url.endsWith("/stripe/subscription/preview")) {
      return jsonResponse(200, {
        code: 200,
        msg: "ok",
        data: {
          currency: "usd",
          amount_due_now: 30,
          current_period_end: "2030-02-01T00:00:00Z",
          next_billing_at: "2030-02-01T00:00:00Z",
          target_plan: "pro",
          target_interval: "monthly",
          change_mode: "immediate_prorated",
          immediate_charge: true,
          effective_at_period_end: false,
          message: "preview ready"
        }
      });
    }

    if (url.endsWith("/stripe/subscription/change")) {
      return jsonResponse(200, {
        code: 200,
        msg: "ok",
        data: {
          status: "active",
          plan: "pro",
          billing_cycle: "monthly",
          change_mode: "immediate_prorated",
          provider_subscription_id: "sub_1",
          message: "subscription changed"
        }
      });
    }

    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        url: "https://billing.stripe.test/session_123"
      }
    });
  }) as typeof fetch;

  const preview = await api.previewSubscriptionChange("jwt-token", {
    plan: "pro",
    interval: "monthly"
  });
  const change = await api.changeSubscription("jwt-token", {
    plan: "pro",
    interval: "monthly",
    change_mode: "immediate_prorated"
  });
  const portal = await api.createBillingPortalSession("jwt-token", "https://app.example.com/billing");

  assert.equal(calls[0]?.url, "https://api.example.com/api/v1/stripe/subscription/preview");
  assert.deepEqual(calls[0]?.body, {
    plan: "pro",
    interval: "monthly"
  });
  assert.equal(calls[1]?.url, "https://api.example.com/api/v1/stripe/subscription/change");
  assert.deepEqual(calls[1]?.body, {
    plan: "pro",
    interval: "monthly",
    change_mode: "immediate_prorated"
  });
  assert.equal(calls[2]?.url, "https://api.example.com/api/v1/stripe/portal/session");
  assert.deepEqual(calls[2]?.body, {
    return_url: "https://app.example.com/billing"
  });
  assert.equal(preview.change_mode, "immediate_prorated");
  assert.equal(change.message, "subscription changed");
  assert.equal(portal.url, "https://billing.stripe.test/session_123");
});

test("endTrial and previewEndTrial call the end-trial billing endpoints", async () => {
  const api = loadApiModule();
  const calls: Array<{ url: string; method?: string }> = [];

  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === "string" ? input : String(input);
    calls.push({ url, method: init?.method });

    if (url.endsWith("/stripe/subscription/end-trial/preview")) {
      return jsonResponse(200, {
        code: 200,
        msg: "ok",
        data: {
          plan: "pro",
          billing_cycle: "monthly",
          amount_due: 1900,
          currency: "usd",
          current_trial_end: "2026-12-25T12:00:00Z",
          next_billing_at: "2027-01-18T12:00:00Z",
          period_end: "2027-01-18T12:00:00Z",
          message: "ending the trial now will charge the subscription immediately and start the paid billing period"
        }
      });
    }

    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        status: "active",
        subscription_status: "active",
        payment_status: "paid",
        plan: "pro",
        billing_cycle: "monthly",
        provider_subscription_id: "sub_trial",
        invoice_id: "in_paid_1",
        invoice_status: "paid",
        amount_paid: 1900,
        amount_due: 1900,
        currency: "usd",
        current_period_start: "2026-12-18T12:00:00Z",
        current_period_end: "2027-01-18T12:00:00Z",
        next_billing_at: "2027-01-18T12:00:00Z",
        message: "trial ended and subscription is now active"
      }
    });
  }) as typeof fetch;

  const preview = await api.previewEndTrial("jwt-token");
  const result = await api.endTrial("jwt-token");

  assert.deepEqual(calls, [
    { url: "https://api.example.com/api/v1/stripe/subscription/end-trial/preview", method: "POST" },
    { url: "https://api.example.com/api/v1/stripe/subscription/end-trial", method: "POST" }
  ]);
  assert.equal(preview.amount_due, 1900);
  assert.equal(preview.currency, "usd");
  assert.equal(preview.next_billing_at, "2027-01-18T12:00:00Z");
  assert.equal(result.status, "active");
  assert.equal(result.payment_status, "paid");
  assert.equal(result.amount_paid, 1900);
});

test("credits checkout leaves price selection to the backend", async () => {
  const api = loadApiModule();
  let requestBody: unknown;

  globalThis.fetch = (async (_input: string | URL | Request, init?: RequestInit) => {
    requestBody = JSON.parse(String(init?.body));
    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: { session_id: "cs_credits", checkout_url: "https://checkout.stripe.test/cs_credits" }
    });
  }) as typeof fetch;

  await api.createCheckoutSession("jwt-token", {
    product_type: "credits",
    quantity: 3,
    success_url: "https://app.example.com/billing?checkout=success",
    cancel_url: "https://app.example.com/billing?checkout=cancelled"
  });

  assert.deepEqual(requestBody, {
    product_type: "credits",
    quantity: 3,
    success_url: "https://app.example.com/billing?checkout=success",
    cancel_url: "https://app.example.com/billing?checkout=cancelled"
  });
});

test("invoice, referral, and user helpers map backend payloads correctly", async () => {
  const api = loadApiModule();
  let callIndex = 0;

  globalThis.fetch = (async () => {
    callIndex += 1;
    if (callIndex === 1) {
      return jsonResponse(200, {
        code: 200,
        msg: "ok",
        data: {
          items: [
            {
              ID: "inv_1",
              AmountUSD: 29,
              Status: "paid",
              Period: "2026-05",
              PDFURL: "https://example.com/invoice.pdf",
              CreatedAt: "2030-01-01T00:00:00Z"
            }
          ],
          total: 1,
          page: 1,
          limit: 10
        }
      });
    }
    if (callIndex === 2) {
      return jsonResponse(200, {
        code: 200,
        msg: "ok",
        data: {
          TotalReferred: 3,
          Activated: 2,
          Pending: 1,
          TotalRewardCredits: 80
        }
      });
    }
    return jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        items: [
          {
            ID: 10,
            Code: "REF123",
            ReferrerID: "user_ref",
            RefereeID: "user_new",
            Status: "activated",
            ActivatedAt: "2030-01-05T00:00:00Z",
            ExpiresAt: null,
            RewardCredits: 50,
            CreatedAt: "2030-01-01T00:00:00Z",
            UpdatedAt: "2030-01-05T00:00:00Z"
          }
        ],
        total: 1,
        page: 1,
        limit: 20
      }
    });
  }) as typeof fetch;

  const invoices = await api.listInvoices("jwt-token");
  const stats = await api.getReferralStats("jwt-token");
  const referrals = await api.listReferrals("jwt-token");

  assert.deepEqual(invoices, {
    items: [
      {
        id: "inv_1",
        amount_usd: 29,
        status: "paid",
        period: "2026-05",
        pdf_url: "https://example.com/invoice.pdf",
        created_at: "2030-01-01T00:00:00Z"
      }
    ],
    total: 1,
    page: 1,
    limit: 10
  });

  assert.deepEqual(stats, {
    total_referred: 3,
    activated: 2,
    pending: 1,
    total_reward_credits: 80
  });

  assert.deepEqual(referrals, {
    items: [
      {
        id: 10,
        code: "REF123",
        referrer_id: "user_ref",
        referee_id: "user_new",
        status: "activated",
        activated_at: "2030-01-05T00:00:00Z",
        expires_at: null,
        reward_credits: 50,
        created_at: "2030-01-01T00:00:00Z",
        updated_at: "2030-01-05T00:00:00Z"
      }
    ],
    total: 1,
    page: 1,
    limit: 20
  });

  assert.equal(api.userLabel({ id: "user_1", email: "user@example.com", username: "alice" }), "alice");
  assert.equal(api.userLabel({ id: "user_2", email: "user@example.com" }), "user@example.com");
  assert.equal(api.userLabel({ id: "user_3", email: "" }), "user_3");
  assert.equal(api.userLabel(null), "anonymous");
});

test("membership, purchase history and scheduled cancellation use authenticated contracts",async()=>{
 const api=loadApiModule();const calls:Array<{url:string;method:string;authorization:string}>=[];
 globalThis.fetch=(async(input,init)=>{calls.push({url:String(input),method:init?.method||"GET",authorization:new Headers(init?.headers).get("Authorization")||""});return jsonResponse(200,{code:200,data:{items:[],total:0,status:"ok"}})}) as typeof fetch;
 await api.getMembership("test-token");await api.listPurchases("test-token",2,10);await api.cancelScheduledChange("test-token");
 assert.deepEqual(calls.map(v=>v.url),["https://api.example.com/api/v1/account/membership","https://api.example.com/api/v1/billing/purchases?page=2&limit=10","https://api.example.com/api/v1/stripe/subscription/scheduled-change/cancel"]);
 assert.equal(calls[2].method,"POST");assert.ok(calls.every(v=>v.authorization==="Bearer test-token"));
});

test("listInvoices maps unpaid amount breakdown and hosted payment URL", async () => {
  const api = loadApiModule();
  globalThis.fetch = (async () =>
    jsonResponse(200, {
      code: 200,
      msg: "ok",
      data: {
        items: [
          {
            ID: "inv_unpaid",
            AmountUSD: 149,
            AmountPaid: 0,
            AmountRemaining: 14900,
            Status: "open",
            Period: "2026-12",
            PDFURL: "https://invoice.stripe.com/i/test/unpaid.pdf",
            HostedInvoiceURL: "https://invoice.stripe.com/i/test/pay",
            CreatedAt: "2030-01-01T00:00:00Z"
          }
        ],
        total: 1,
        page: 1,
        limit: 10
      }
    })) as typeof fetch;

  const result = await api.listInvoices("jwt-token", 1, 10);
  assert.deepEqual(result, {
    items: [
      {
        id: "inv_unpaid",
        amount_usd: 149,
        amount_paid: 0,
        amount_remaining: 14900,
        status: "open",
        period: "2026-12",
        pdf_url: "https://invoice.stripe.com/i/test/unpaid.pdf",
        hosted_invoice_url: "https://invoice.stripe.com/i/test/pay",
        created_at: "2030-01-01T00:00:00Z"
      }
    ],
    total: 1,
    page: 1,
    limit: 10
  });
});
