export namespace main {
	
	export class AuthChallenge {
	    id: string;
	    service: string;
	    kind: string;
	    message: string;
	    execution?: string;
	    captcha_image?: string;
	    dynamic_sent: boolean;
	    dynamic_hint?: string;
	    code_field?: string;
	    event_id?: string;
	    phone?: string;
	    need_phone_input?: boolean;
	    send_url?: string;
	    page_url?: string;
	    updated_at: string;
	
	    static createFrom(source: any = {}) {
	        return new AuthChallenge(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.service = source["service"];
	        this.kind = source["kind"];
	        this.message = source["message"];
	        this.execution = source["execution"];
	        this.captcha_image = source["captcha_image"];
	        this.dynamic_sent = source["dynamic_sent"];
	        this.dynamic_hint = source["dynamic_hint"];
	        this.code_field = source["code_field"];
	        this.event_id = source["event_id"];
	        this.phone = source["phone"];
	        this.need_phone_input = source["need_phone_input"];
	        this.send_url = source["send_url"];
	        this.page_url = source["page_url"];
	        this.updated_at = source["updated_at"];
	    }
	}
	export class ActionResult {
	    ok: boolean;
	    message: string;
	    mobile?: string;
	    challenge?: AuthChallenge;
	
	    static createFrom(source: any = {}) {
	        return new ActionResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.ok = source["ok"];
	        this.message = source["message"];
	        this.mobile = source["mobile"];
	        this.challenge = this.convertValues(source["challenge"], AuthChallenge);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ActivityEntry {
	    id: string;
	    timestamp: string;
	    unix_ms: number;
	    type: string;
	    service: string;
	    title: string;
	    detail: string;
	    duration_ms: number;
	    status: string;
	
	    static createFrom(source: any = {}) {
	        return new ActivityEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.timestamp = source["timestamp"];
	        this.unix_ms = source["unix_ms"];
	        this.type = source["type"];
	        this.service = source["service"];
	        this.title = source["title"];
	        this.detail = source["detail"];
	        this.duration_ms = source["duration_ms"];
	        this.status = source["status"];
	    }
	}
	
	export class ServiceStatus {
	    name: string;
	    logged_in: boolean;
	    valid: boolean;
	    token_hint: string;
	    last_auth: string;
	    cookie_count: number;
	
	    static createFrom(source: any = {}) {
	        return new ServiceStatus(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.logged_in = source["logged_in"];
	        this.valid = source["valid"];
	        this.token_hint = source["token_hint"];
	        this.last_auth = source["last_auth"];
	        this.cookie_count = source["cookie_count"];
	    }
	}
	export class AuthStatusResult {
	    username: string;
	    has_password: boolean;
	    wos: ServiceStatus;
	    cnki: ServiceStatus;
	    paused_reason?: string;
	    challenge?: AuthChallenge;
	
	    static createFrom(source: any = {}) {
	        return new AuthStatusResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.username = source["username"];
	        this.has_password = source["has_password"];
	        this.wos = this.convertValues(source["wos"], ServiceStatus);
	        this.cnki = this.convertValues(source["cnki"], ServiceStatus);
	        this.paused_reason = source["paused_reason"];
	        this.challenge = this.convertValues(source["challenge"], AuthChallenge);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class ChartDatum {
	    label: string;
	    value: number;
	
	    static createFrom(source: any = {}) {
	        return new ChartDatum(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.value = source["value"];
	    }
	}
	export class DashboardData {
	    range: string;
	    total_requests: number;
	    total_searches: number;
	    total_downloads: number;
	    success_rate: number;
	    bar_data: ChartDatum[];
	    line_data: ChartDatum[];
	    peak: number;
	    average: number;
	    low: number;
	    recent_entries: ActivityEntry[];
	
	    static createFrom(source: any = {}) {
	        return new DashboardData(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.range = source["range"];
	        this.total_requests = source["total_requests"];
	        this.total_searches = source["total_searches"];
	        this.total_downloads = source["total_downloads"];
	        this.success_rate = source["success_rate"];
	        this.bar_data = this.convertValues(source["bar_data"], ChartDatum);
	        this.line_data = this.convertValues(source["line_data"], ChartDatum);
	        this.peak = source["peak"];
	        this.average = source["average"];
	        this.low = source["low"];
	        this.recent_entries = this.convertValues(source["recent_entries"], ActivityEntry);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class LogEntry {
	    id: number;
	    timestamp: string;
	    level: string;
	    message: string;
	
	    static createFrom(source: any = {}) {
	        return new LogEntry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.timestamp = source["timestamp"];
	        this.level = source["level"];
	        this.message = source["message"];
	    }
	}
	export class SandboxFileInfo {
	    name: string;
	    relative_path: string;
	    size_bytes: number;
	    size_human: string;
	    // Go type: time
	    mod_time: any;
	    is_dir: boolean;
	
	    static createFrom(source: any = {}) {
	        return new SandboxFileInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.relative_path = source["relative_path"];
	        this.size_bytes = source["size_bytes"];
	        this.size_human = source["size_human"];
	        this.mod_time = this.convertValues(source["mod_time"], null);
	        this.is_dir = source["is_dir"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SearchPaperItem {
	    title: string;
	    authors: string;
	    source: string;
	    date: string;
	    doi: string;
	    wos_id: string;
	    url: string;
	    abstract: string;
	
	    static createFrom(source: any = {}) {
	        return new SearchPaperItem(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.title = source["title"];
	        this.authors = source["authors"];
	        this.source = source["source"];
	        this.date = source["date"];
	        this.doi = source["doi"];
	        this.wos_id = source["wos_id"];
	        this.url = source["url"];
	        this.abstract = source["abstract"];
	    }
	}
	
	export class SettingsPayload {
	    username: string;
	    password: string;
	    has_password: boolean;
	    port: number;
	    listen_public: boolean;
	    download_path: string;
	    local_pdf_roots: string[];
	    unpaywall_email: string;
	    config_path: string;
	    download_abs_dir: string;
	    log_file_path: string;
	
	    static createFrom(source: any = {}) {
	        return new SettingsPayload(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.username = source["username"];
	        this.password = source["password"];
	        this.has_password = source["has_password"];
	        this.port = source["port"];
	        this.listen_public = source["listen_public"];
	        this.download_path = source["download_path"];
	        this.local_pdf_roots = source["local_pdf_roots"];
	        this.unpaywall_email = source["unpaywall_email"];
	        this.config_path = source["config_path"];
	        this.download_abs_dir = source["download_abs_dir"];
	        this.log_file_path = source["log_file_path"];
	    }
	}
	export class SnapshotResult {
	    sse_running: boolean;
	    sse_addr: string;
	    sse_url: string;
	    sse_error?: string;
	    sse_port_in_use: boolean;
	    auth: AuthStatusResult;
	    paper_count: number;
	    paper_size_text: string;
	    paper_bytes: number;
	    version: string;
	
	    static createFrom(source: any = {}) {
	        return new SnapshotResult(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.sse_running = source["sse_running"];
	        this.sse_addr = source["sse_addr"];
	        this.sse_url = source["sse_url"];
	        this.sse_error = source["sse_error"];
	        this.sse_port_in_use = source["sse_port_in_use"];
	        this.auth = this.convertValues(source["auth"], AuthStatusResult);
	        this.paper_count = source["paper_count"];
	        this.paper_size_text = source["paper_size_text"];
	        this.paper_bytes = source["paper_bytes"];
	        this.version = source["version"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

