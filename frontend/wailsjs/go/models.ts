export namespace main {
	
	export class CapturePreview {
	    imageDataUrl: string;
	    width: number;
	    height: number;
	    captureMode: string;
	
	    static createFrom(source: any = {}) {
	        return new CapturePreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.imageDataUrl = source["imageDataUrl"];
	        this.width = source["width"];
	        this.height = source["height"];
	        this.captureMode = source["captureMode"];
	    }
	}
	export class ROI {
	    x: number;
	    y: number;
	    w: number;
	    h: number;
	
	    static createFrom(source: any = {}) {
	        return new ROI(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.x = source["x"];
	        this.y = source["y"];
	        this.w = source["w"];
	        this.h = source["h"];
	    }
	}
	export class EngineConfig {
	    apiKey: string;
	    model: string;
	    targetHwnd: string;
	    targetTitle: string;
	    captureMode: string;
	    sceneMode: string;
	    roi: ROI;
	    sourceLang: string;
	    targetLang: string;
	    bilingual: boolean;
	    fastNoThinking: boolean;
	    followWindow: boolean;
	    proxyUrl: string;
	    glossary: string;
	
	    static createFrom(source: any = {}) {
	        return new EngineConfig(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.apiKey = source["apiKey"];
	        this.model = source["model"];
	        this.targetHwnd = source["targetHwnd"];
	        this.targetTitle = source["targetTitle"];
	        this.captureMode = source["captureMode"];
	        this.sceneMode = source["sceneMode"];
	        this.roi = this.convertValues(source["roi"], ROI);
	        this.sourceLang = source["sourceLang"];
	        this.targetLang = source["targetLang"];
	        this.bilingual = source["bilingual"];
	        this.fastNoThinking = source["fastNoThinking"];
	        this.followWindow = source["followWindow"];
	        this.proxyUrl = source["proxyUrl"];
	        this.glossary = source["glossary"];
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
	export class ModelOption {
	    id: string;
	    name: string;
	    description: string;
	
	    static createFrom(source: any = {}) {
	        return new ModelOption(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.name = source["name"];
	        this.description = source["description"];
	    }
	}
	
	export class TargetWindow {
	    hwnd: string;
	    pid: number;
	    name: string;
	    title: string;
	    display: string;
	    width: number;
	    height: number;
	
	    static createFrom(source: any = {}) {
	        return new TargetWindow(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.hwnd = source["hwnd"];
	        this.pid = source["pid"];
	        this.name = source["name"];
	        this.title = source["title"];
	        this.display = source["display"];
	        this.width = source["width"];
	        this.height = source["height"];
	    }
	}

}

