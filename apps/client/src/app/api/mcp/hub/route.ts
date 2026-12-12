import { NextRequest, NextResponse } from 'next/server';
import { getCorsHeaders } from '@/lib/constants';
import { enforceMcpAuth, enforceMcpAuthAndQuota } from '@/lib/mcp/request-guard';
import { proxyRequestToGoMcp } from '@/lib/mcp/go-proxy';

function corsHeaders() {
  return getCorsHeaders('GET, POST, OPTIONS');
}

export async function OPTIONS() {
  return new NextResponse(null, {
    status: 204,
    headers: corsHeaders(),
  });
}

export async function GET(req: NextRequest) {
  const cors = corsHeaders();
  try {
    const guard = await enforceMcpAuth(req, { cors });
    if (guard.response) return guard.response;

    // Canonicalize both /api/mcp/hub and its /api/mcp/bookshelf alias onto Go /api/mcp/hub.
    return await proxyRequestToGoMcp(req, '/api/mcp/hub', guard, { rpc: false, cors });
  } catch (error) {
    console.error('Error in GET /api/mcp/hub:', error);
    return NextResponse.json({ error: 'Internal Server Error' }, { status: 500, headers: cors });
  }
}

export async function POST(req: NextRequest) {
  const cors = corsHeaders();
  try {
    const guard = await enforceMcpAuthAndQuota(req, { rpc: true, cors });
    if (guard.response) return guard.response;

    return await proxyRequestToGoMcp(req, '/api/mcp/hub', guard, {
      rpc: true,
      quotaChecked: true,
      cors,
    });
  } catch (error) {
    console.error('Error handling JSON-RPC in /api/mcp/hub:', error);
    return NextResponse.json(
      { jsonrpc: '2.0', error: { code: -32603, message: 'Internal Server Error' }, id: null },
      { status: 500, headers: cors },
    );
  }
}
