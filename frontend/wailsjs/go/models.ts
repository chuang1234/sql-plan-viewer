export namespace advise {
	
	export class Item {
	    id: string;
	    level: string;
	    title: string;
	    why: string;
	    evidence: string[];
	    fix: string;
	    sql: string;
	    nodeId: string;
	    table: string;
	
	    static createFrom(source: any = {}) {
	        return new Item(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.level = source["level"];
	        this.title = source["title"];
	        this.why = source["why"];
	        this.evidence = source["evidence"];
	        this.fix = source["fix"];
	        this.sql = source["sql"];
	        this.nodeId = source["nodeId"];
	        this.table = source["table"];
	    }
	}
	export class Stats {
	    nodes: number;
	    seqScans: number;
	    diskSorts: number;
	    maxDevRatio: number;
	    maxDevNode: string;
	    execMs: number;
	    analyzed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Stats(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.nodes = source["nodes"];
	        this.seqScans = source["seqScans"];
	        this.diskSorts = source["diskSorts"];
	        this.maxDevRatio = source["maxDevRatio"];
	        this.maxDevNode = source["maxDevNode"];
	        this.execMs = source["execMs"];
	        this.analyzed = source["analyzed"];
	    }
	}
	export class Report {
	    verdict: string;
	    level: string;
	    items: Item[];
	    stats: Stats;
	    ok: boolean;
	
	    static createFrom(source: any = {}) {
	        return new Report(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.verdict = source["verdict"];
	        this.level = source["level"];
	        this.items = this.convertValues(source["items"], Item);
	        this.stats = this.convertValues(source["stats"], Stats);
	        this.ok = source["ok"];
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

export namespace guard {
	
	export class Check {
	    label: string;
	    ok: boolean;
	    detail: string;
	
	    static createFrom(source: any = {}) {
	        return new Check(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.label = source["label"];
	        this.ok = source["ok"];
	        this.detail = source["detail"];
	    }
	}
	export class Report {
	    allowed: boolean;
	    statement: string;
	    reason: string;
	    checks: Check[];
	    digest: string;
	
	    static createFrom(source: any = {}) {
	        return new Report(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.allowed = source["allowed"];
	        this.statement = source["statement"];
	        this.reason = source["reason"];
	        this.checks = this.convertValues(source["checks"], Check);
	        this.digest = source["digest"];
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

export namespace main {
	
	export class ExplainResponse {
	    report: guard.Report;
	    result?: plan.Result;
	    advice?: advise.Report;
	    error: string;
	
	    static createFrom(source: any = {}) {
	        return new ExplainResponse(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.report = this.convertValues(source["report"], guard.Report);
	        this.result = this.convertValues(source["result"], plan.Result);
	        this.advice = this.convertValues(source["advice"], advise.Report);
	        this.error = source["error"];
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

export namespace plan {
	
	export class KV {
	    k: string;
	    v: string;
	
	    static createFrom(source: any = {}) {
	        return new KV(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.k = source["k"];
	        this.v = source["v"];
	    }
	}
	export class Node {
	    id: string;
	    kind: string;
	    title: string;
	    sub: string;
	    rows: string;
	    cost: number;
	    costShare: number;
	    flags: string[];
	    details: KV[];
	    children: Node[];
	    depth: number;
	    seq: number;
	    estRows: number;
	    actualRows: number;
	    hasActual: boolean;
	    actualMs: number;
	    loops: number;
	    rowRatio: number;
	
	    static createFrom(source: any = {}) {
	        return new Node(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.kind = source["kind"];
	        this.title = source["title"];
	        this.sub = source["sub"];
	        this.rows = source["rows"];
	        this.cost = source["cost"];
	        this.costShare = source["costShare"];
	        this.flags = source["flags"];
	        this.details = this.convertValues(source["details"], KV);
	        this.children = this.convertValues(source["children"], Node);
	        this.depth = source["depth"];
	        this.seq = source["seq"];
	        this.estRows = source["estRows"];
	        this.actualRows = source["actualRows"];
	        this.hasActual = source["hasActual"];
	        this.actualMs = source["actualMs"];
	        this.loops = source["loops"];
	        this.rowRatio = source["rowRatio"];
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
	export class Result {
	    driver: string;
	    explainSql: string;
	    root?: Node;
	    raw: string;
	    totalCost: number;
	    elapsedMs: number;
	    notes: string[];
	    analyzed: boolean;
	    execMs: number;
	
	    static createFrom(source: any = {}) {
	        return new Result(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.driver = source["driver"];
	        this.explainSql = source["explainSql"];
	        this.root = this.convertValues(source["root"], Node);
	        this.raw = source["raw"];
	        this.totalCost = source["totalCost"];
	        this.elapsedMs = source["elapsedMs"];
	        this.notes = source["notes"];
	        this.analyzed = source["analyzed"];
	        this.execMs = source["execMs"];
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

export namespace store {
	
	export class Column {
	    name: string;
	    type: string;
	    nullable: boolean;
	    default: string;
	    key: string;
	    extra: string;
	    comment: string;
	
	    static createFrom(source: any = {}) {
	        return new Column(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.type = source["type"];
	        this.nullable = source["nullable"];
	        this.default = source["default"];
	        this.key = source["key"];
	        this.extra = source["extra"];
	        this.comment = source["comment"];
	    }
	}
	export class Config {
	    driver: string;
	    host: string;
	    port: number;
	    user: string;
	    password: string;
	    database: string;
	    file: string;
	
	    static createFrom(source: any = {}) {
	        return new Config(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.driver = source["driver"];
	        this.host = source["host"];
	        this.port = source["port"];
	        this.user = source["user"];
	        this.password = source["password"];
	        this.database = source["database"];
	        this.file = source["file"];
	    }
	}
	export class Index {
	    name: string;
	    columns: string[];
	    unique: boolean;
	    type: string;
	
	    static createFrom(source: any = {}) {
	        return new Index(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.columns = source["columns"];
	        this.unique = source["unique"];
	        this.type = source["type"];
	    }
	}
	export class Info {
	    driver: string;
	    version: string;
	    database: string;
	    endpoint: string;
	    readOnly: boolean;
	    namespace: string;
	    analyzeMode: string;
	    analyzeNote: string;
	
	    static createFrom(source: any = {}) {
	        return new Info(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.driver = source["driver"];
	        this.version = source["version"];
	        this.database = source["database"];
	        this.endpoint = source["endpoint"];
	        this.readOnly = source["readOnly"];
	        this.namespace = source["namespace"];
	        this.analyzeMode = source["analyzeMode"];
	        this.analyzeNote = source["analyzeNote"];
	    }
	}
	export class Schema {
	    name: string;
	    tables: number;
	
	    static createFrom(source: any = {}) {
	        return new Schema(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.tables = source["tables"];
	    }
	}
	export class Table {
	    schema: string;
	    name: string;
	    type: string;
	    rows: number;
	    size: number;
	    comment: string;
	
	    static createFrom(source: any = {}) {
	        return new Table(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schema = source["schema"];
	        this.name = source["name"];
	        this.type = source["type"];
	        this.rows = source["rows"];
	        this.size = source["size"];
	        this.comment = source["comment"];
	    }
	}
	export class TableDetail {
	    table: Table;
	    columns: Column[];
	    indexes: Index[];
	    ddl: string;
	
	    static createFrom(source: any = {}) {
	        return new TableDetail(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.table = this.convertValues(source["table"], Table);
	        this.columns = this.convertValues(source["columns"], Column);
	        this.indexes = this.convertValues(source["indexes"], Index);
	        this.ddl = source["ddl"];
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

