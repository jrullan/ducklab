"""Engine-owned interaction runner. Input is data: HTML and declarative checks."""
import json
import sys

try:
    from playwright.sync_api import expect, sync_playwright
except ImportError:
    print("Install Playwright for the engine's Python and run python -m playwright install chromium.")
    sys.exit(2)

CSP = "<meta http-equiv=\"Content-Security-Policy\" content=\"default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline'; img-src data:; media-src data:; form-action 'none'; base-uri 'none'\">"


def verify(browser, candidate):
    for check in candidate["checks"]:
        with browser.new_context(offline=True, service_workers="block", accept_downloads=False) as context:
            context.route("**/*", lambda route: route.abort())
            page = context.new_page()
            page.set_default_timeout(3000)
            errors = []
            page.on("pageerror", lambda error: errors.append(str(error)[:300]))
            page.set_content('<iframe sandbox="allow-scripts" width="960" height="540"></iframe>')
            page.locator("iframe").evaluate("(frame, html) => frame.srcdoc = html", "<!doctype html>" + CSP + candidate["html"])
            frame = page.frame_locator("iframe")
            target = frame.locator(check["target"])
            observed = frame.locator(check["observe"])
            expect(target).to_be_visible()
            if observed.count() and observed.is_visible() and check["expected"] in observed.inner_text():
                raise ValueError("Expected text is already visible before the interaction")
            if check.get("key"):
                target.press(check["key"])
            else:
                target.click()
            expect(observed).to_be_visible()
            expect(observed).to_contain_text(check["expected"])
            if errors:
                raise ValueError(errors[0])


def main():
    candidate = json.load(sys.stdin)
    with sync_playwright() as playwright:
        try:
            browser = playwright.chromium.launch(chromium_sandbox=True)
        except Exception as error:
            print("Chromium could not start with its sandbox enabled.", str(error).splitlines()[0])
            return 2
        try:
            verify(browser, candidate)
        except Exception as error:
            print(str(error)[:800])
            return 1
        finally:
            browser.close()
    return 0


sys.exit(main())
