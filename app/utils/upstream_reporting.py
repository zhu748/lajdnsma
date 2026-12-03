"""Observe actual upstream attempts, including generators, without reading ahead."""
import asyncio
from contextvars import ContextVar
from functools import wraps
import sys

_current_attempt = ContextVar('upstream_attempt', default=None)


def _report():
    module = sys.modules.get('app.utils.logging')
    context = getattr(module, '_current_request_report', None)
    return context.get() if context else None


def _payload(value):
    if isinstance(value, dict):
        return value
    data = getattr(value, 'data', None)
    if isinstance(data, dict):
        return data
    if hasattr(value, 'model_dump'):
        # Diagnostics do not need JSON encoding. SDK thought signatures can be
        # arbitrary bytes and must never cause a generation to fail here.
        return value.model_dump(mode='python', by_alias=True, exclude_none=True)
    return {}


class Attempt:
    def __init__(self, backend, model='', key='', streaming=False):
        self.report = _report()
        self.record = self.report.begin_attempt(backend, model, key, streaming) if self.report else None

    def observe(self, value):
        if self.record:
            if getattr(value, 'object', None) == 'list':
                return  # Embedding adapter emits synthetic zeros; provider has no usage.
            try:
                self.report.observe_attempt(self.record, _payload(value))
            except Exception:
                self.record['observation_incomplete'] = True

    def finish(self, error=None):
        if self.record:
            self.report.end_attempt(self.record, error)


def observe_upstream(backend, *, streaming=False):
    def decorate(fn):
        if streaming:
            @wraps(fn)
            async def generator(self, request, *args, **kwargs):
                attempt = Attempt(backend, getattr(request, 'model', ''), getattr(self, 'api_key', ''), True)
                token = _current_attempt.set(attempt.record)
                source = fn(self, request, *args, **kwargs)
                error = None
                try:
                    async for chunk in source:
                        attempt.observe(chunk)
                        yield chunk
                except BaseException as exc:
                    error = exc
                    raise
                finally:
                    try:
                        await source.aclose()
                    finally:
                        attempt.finish(error)
                        _current_attempt.reset(token)
            return generator
        @wraps(fn)
        async def call(self, request, *args, **kwargs):
            attempt = Attempt(backend, getattr(request, 'model', ''), getattr(self, 'api_key', ''))
            token = _current_attempt.set(attempt.record)
            error = None
            try:
                result = await fn(self, request, *args, **kwargs)
                attempt.observe(result)
                return result
            except BaseException as exc:
                error = exc
                raise
            finally:
                attempt.finish(error)
                _current_attempt.reset(token)
        return call
    return decorate


async def tracked_sdk_call(method, *, backend='Vertex AI', **kwargs):
    from app.utils.debug_capture import (
        record_upstream_error,
        record_upstream_request,
        record_upstream_response_body,
    )
    from app.utils.request_params import extract_vertex_upstream_params

    streaming = bool(kwargs.get('stream')) or getattr(method, '__name__', '') == 'generate_content_stream'
    attempt = Attempt(backend, kwargs.get('model', ''), streaming=streaming)
    token = _current_attempt.set(attempt.record)
    if isinstance(kwargs.get('config'), dict):
        try:
            cfg_params = extract_vertex_upstream_params(kwargs['config'], model=kwargs.get('model', ''))
            record_request_params(cfg_params)
        except Exception:
            pass
    method_label = getattr(method, '__qualname__', None) or getattr(method, '__name__', 'sdk_call')
    record_upstream_request(method='SDK', url=f'{backend}:{method_label}', body=kwargs)
    try:
        result = await method(**kwargs)
        if not streaming:
            record_upstream_response_body(result, is_stream=False)
            attempt.observe(result)
            attempt.finish()
            return result
    except BaseException as exc:
        resp = getattr(exc, 'response', None)
        status = getattr(resp, 'status_code', None) or getattr(exc, 'status_code', None) or getattr(exc, 'code', None)
        raw_err = getattr(resp, 'text', None) if resp is not None else None
        record_upstream_error(
            status_code=status if isinstance(status, int) else None,
            headers=dict(resp.headers) if resp is not None and getattr(resp, 'headers', None) else None,
            error_type=type(exc).__name__,
            error_message=str(exc),
            raw_body=raw_err if raw_err is not None else str(exc),
        )
        attempt.finish(exc)
        raise
    finally:
        _current_attempt.reset(token)

    async def consume():
        token = _current_attempt.set(attempt.record)
        error = None
        try:
            async for chunk in result:
                record_upstream_response_body(chunk, is_stream=True)
                attempt.observe(chunk)
                yield chunk
        except BaseException as exc:
            error = exc
            resp = getattr(exc, 'response', None)
            status = getattr(resp, 'status_code', None) or getattr(exc, 'status_code', None) or getattr(exc, 'code', None)
            raw_err = getattr(resp, 'text', None) if resp is not None else None
            record_upstream_error(
                status_code=status if isinstance(status, int) else None,
                headers=dict(resp.headers) if resp is not None and getattr(resp, 'headers', None) else None,
                error_type=type(exc).__name__,
                error_message=str(exc),
                raw_body=raw_err if raw_err is not None else str(exc),
            )
            raise
        finally:
            try:
                if hasattr(result, 'aclose'):
                    await result.aclose()
                elif hasattr(result, 'close'):
                    await result.close()
            finally:
                attempt.finish(error)
                _current_attempt.reset(token)
    return consume()


def record_request_params(updates: dict | None):
    report = _report()
    if report is None or not isinstance(updates, dict) or not updates:
        return
    try:
        attempt = _current_attempt.get()
        if hasattr(report, 'record_params'):
            report.record_params(updates, attempt=attempt)
    except Exception:
        pass


def route_request(backend, request):
    report = _report()
    if report:
        report.backend = backend
        report.requested_model = report.requested_model or getattr(request, 'model', '')
        report.model = getattr(request, 'model', '') or report.model
        report.request_stream = bool(getattr(request, 'stream', False))
        try:
            from app.utils.request_params import extract_request_object_params
            record_request_params(extract_request_object_params(request))
        except Exception:
            pass
        report.event('路由确定', backend=backend, model=report.model)
